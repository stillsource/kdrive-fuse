package fuse

import (
	"context"
	"log/slog"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

// DirNode represents a kDrive directory.
type DirNode struct {
	fs.Inode
	kdfs     *KDriveFS
	folderID int64
}

var _ fs.NodeLookuper = (*DirNode)(nil)
var _ fs.NodeReaddirer = (*DirNode)(nil)
var _ fs.NodeGetattrer = (*DirNode)(nil)
var _ fs.NodeCreater = (*DirNode)(nil)
var _ fs.NodeMkdirer = (*DirNode)(nil)
var _ fs.NodeUnlinker = (*DirNode)(nil)
var _ fs.NodeRmdirer = (*DirNode)(nil)
var _ fs.NodeRenamer = (*DirNode)(nil)
var _ fs.NodeStatfser = (*DirNode)(nil)

// Getattr returns directory attributes.
func (d *DirNode) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = 0o755 | syscall.S_IFDIR
	d.kdfs.applyOwner(&out.Attr)
	out.SetTimeout(30 * time.Second)
	return 0
}

// Statfs reports filesystem-level statistics. The load-bearing field is NameLen:
// without a Statfs handler, go-fuse leaves it 0, and GUI file managers query
// f_namemax (statvfs) before creating an entry — seeing 0, they reject every
// name as "too long", even a single character (`mkdir` from a shell still works
// because it does not consult f_namemax). We report 255, kDrive's name limit and
// the cap enforced by domain.ValidateName. Bsize and a large nominal free space
// keep df and file managers coherent; the real quota is enforced server-side.
func (d *DirNode) Statfs(_ context.Context, out *fuse.StatfsOut) syscall.Errno {
	const blocks uint64 = 1 << 32 // ~16 TiB of 4 KiB blocks — nominal "space available"
	out.NameLen = 255
	out.Bsize = 4096
	out.Frsize = 4096
	out.Blocks = blocks
	out.Bfree = blocks
	out.Bavail = blocks
	return 0
}

func (d *DirNode) list(ctx context.Context) ([]domain.FileInfo, error) {
	return d.kdfs.ListDir.Execute(ctx, d.folderID)
}

// Readdir streams directory entries from the cached (or freshly fetched) listing.
func (d *DirNode) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	files, err := d.list(ctx)
	if err != nil {
		slog.Warn("readdir failed", "folder", d.folderID, "err", err)
		return nil, toErrno(err)
	}
	entries := make([]fuse.DirEntry, 0, len(files))
	for _, f := range files {
		mode := uint32(syscall.S_IFREG)
		if f.IsDir() {
			mode = syscall.S_IFDIR
		}
		entries = append(entries, fuse.DirEntry{
			Mode: mode,
			Name: f.Name,
			Ino:  uint64(f.ID),
		})
	}
	return fs.NewListDirStream(entries), 0
}

// Lookup resolves a named child to a DirNode or FileNode.
func (d *DirNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	files, err := d.list(ctx)
	if err != nil {
		return nil, toErrno(err)
	}
	for _, f := range files {
		if f.Name != name {
			continue
		}
		out.SetAttrTimeout(30 * time.Second)
		out.SetEntryTimeout(30 * time.Second)
		d.kdfs.applyOwner(&out.Attr)
		if f.IsDir() {
			out.Mode = 0o755 | syscall.S_IFDIR
			node := &DirNode{kdfs: d.kdfs, folderID: f.ID}
			return d.NewInode(ctx, node, fs.StableAttr{Mode: syscall.S_IFDIR, Ino: uint64(f.ID)}), 0
		}
		// The kernel may still hold this file's inode: go-fuse would keep its
		// old node and drop a new one, so refresh the node it holds.
		// shortcut: found by name only; a file renamed remotely keeps its old
		// metadata until the kernel forgets the inode.
		if ch := d.GetChild(name); ch != nil && ch.StableAttr().Ino == uint64(f.ID) {
			if cur, ok := ch.Operations().(*FileNode); ok {
				cur.refresh(f)
				cur.fillAttr(cur.getInfo(), &out.Attr)
				return ch, 0
			}
		}
		node := &FileNode{kdfs: d.kdfs, info: f}
		node.fillAttr(f, &out.Attr)
		return d.NewInode(ctx, node, fs.StableAttr{Mode: syscall.S_IFREG, Ino: uint64(f.ID)}), 0
	}
	return nil, syscall.ENOENT
}

// Mkdir creates a new directory.
func (d *DirNode) Mkdir(ctx context.Context, name string, _ uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if d.kdfs.ReadOnly {
		return nil, syscall.EROFS
	}
	info, err := d.kdfs.MakeDir.Execute(ctx, d.folderID, name)
	if err != nil {
		slog.Warn("mkdir failed", "parent", d.folderID, "name", name, "err", err)
		return nil, toErrno(err)
	}

	out.Mode = 0o755 | syscall.S_IFDIR
	out.SetAttrTimeout(30 * time.Second)
	out.SetEntryTimeout(30 * time.Second)
	d.kdfs.applyOwner(&out.Attr)
	node := &DirNode{kdfs: d.kdfs, folderID: info.ID}
	return d.NewInode(ctx, node, fs.StableAttr{Mode: syscall.S_IFDIR, Ino: uint64(info.ID)}), 0
}

// nextTempIno numbers the files being created; see Create.
var nextTempIno atomic.Uint64

// Create makes a new file placeholder and returns a writable handle.
// The real ID is assigned after the upload completes (patched via onUploaded).
// Overwriting an existing file does not go through here — the kernel resolves it
// via Lookup and opens it writable, which the write handle treats as an edit
// (replace) of the existing remote file.
func (d *DirNode) Create(ctx context.Context, name string, _ uint32, _ uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	if d.kdfs.ReadOnly {
		return nil, nil, 0, syscall.EROFS
	}
	// Temporary inode number, stable during the handle's lifetime and replaced
	// on the next Lookup. The top bit keeps it apart from kDrive ids; the
	// counter keeps two new files apart.
	tmpIno := 1<<63 | nextTempIno.Add(1)
	node := &FileNode{kdfs: d.kdfs, info: domain.FileInfo{Name: name}}
	child := d.NewInode(ctx, node, fs.StableAttr{Mode: syscall.S_IFREG, Ino: tmpIno})

	wh, err := newWriteHandle(d.kdfs.TempDir, d.kdfs.SeedContent, d.kdfs.CommitWrite, d.folderID, 0, name, func(info domain.FileInfo) {
		// CommitWrite already invalidates the parent listing; only patch the node.
		node.setInfo(info)
	})
	if err != nil {
		slog.Error("create tempfile", "err", err)
		return nil, nil, 0, syscall.EIO
	}
	// Linked like in Open, so an ftruncate before close reaches the buffer.
	wh.node = node
	wh.progress = d.kdfs.UploadProgress
	node.wh = wh

	out.Mode = 0o644 | syscall.S_IFREG
	out.SetAttrTimeout(30 * time.Second)
	out.SetEntryTimeout(30 * time.Second)
	d.kdfs.applyOwner(&out.Attr)
	return child, wh, 0, 0
}

// Unlink soft-deletes a file.
func (d *DirNode) Unlink(ctx context.Context, name string) syscall.Errno {
	if d.kdfs.ReadOnly {
		return syscall.EROFS
	}
	return d.removeChild(ctx, name, false)
}

// Rmdir soft-deletes a directory.
func (d *DirNode) Rmdir(ctx context.Context, name string) syscall.Errno {
	if d.kdfs.ReadOnly {
		return syscall.EROFS
	}
	return d.removeChild(ctx, name, true)
}

func (d *DirNode) removeChild(ctx context.Context, name string, wantDir bool) syscall.Errno {
	files, err := d.list(ctx)
	if err != nil {
		return toErrno(err)
	}
	for _, f := range files {
		if f.Name != name {
			continue
		}
		if f.IsDir() != wantDir {
			if wantDir {
				return syscall.ENOTDIR
			}
			return syscall.EISDIR
		}
		if err := d.kdfs.DeleteEntry.Execute(ctx, f.ID, d.folderID); err != nil {
			slog.Warn("delete failed", "file", f.ID, "err", err)
			return toErrno(err)
		}
		return 0
	}
	return syscall.ENOENT
}

// Rename relocates and/or renames a child. Like rename(2), an existing target
// is replaced. The API refuses a rename onto a used name, so the target is
// soft-deleted first: if the rename then fails, it is still in the trash.
func (d *DirNode) Rename(ctx context.Context, name string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	if d.kdfs.ReadOnly {
		return syscall.EROFS
	}
	files, err := d.list(ctx)
	if err != nil {
		return toErrno(err)
	}
	var src domain.FileInfo
	for _, f := range files {
		if f.Name == name {
			src = f
			break
		}
	}
	if src.ID == 0 {
		return syscall.ENOENT
	}

	target, ok := newParent.(*DirNode)
	if !ok {
		return syscall.EXDEV
	}
	if flags&fs.RENAME_EXCHANGE != 0 {
		return syscall.ENOTSUP
	}
	noReplace := flags&renameNoReplace != 0
	if errno := target.dropRenameTarget(ctx, src, d.folderID, newName, noReplace); errno != 0 {
		return errno
	}

	if err := d.kdfs.RenameEntry.Execute(ctx, src.ID, d.folderID, target.folderID, name, newName); err != nil {
		slog.Warn("rename failed", "file", src.ID, "dest", target.folderID, "newName", newName, "err", err)
		return toErrno(err)
	}
	return 0
}

// renameNoReplace is RENAME_NOREPLACE from rename(2). go-fuse only exports
// RENAME_EXCHANGE.
const renameNoReplace = 0x1

// dropRenameTarget makes room for src, coming from folder srcDir, under
// newName in d, with the rules of rename(2): a file can't replace a directory
// or the reverse, and a directory target must be empty. Nothing is deleted
// when the rename is bound to fail.
func (d *DirNode) dropRenameTarget(ctx context.Context, src domain.FileInfo, srcDir int64, newName string, noReplace bool) syscall.Errno {
	files, err := d.list(ctx)
	if err != nil {
		return toErrno(err)
	}
	moving := srcDir != d.folderID
	var dst domain.FileInfo
	for _, f := range files {
		switch {
		case f.Name == newName:
			dst = f
		case moving && f.Name == src.Name:
			// RenameEntry moves before it renames, and the API refuses
			// the move onto a used name.
			return syscall.EIO
		}
	}
	switch {
	case dst.ID == 0 || dst.ID == src.ID:
		return 0
	case noReplace:
		// The kernel answers EEXIST itself unless its name cache is stale.
		return syscall.EEXIST
	case src.IsDir() && !dst.IsDir():
		return syscall.ENOTDIR
	case !src.IsDir() && dst.IsDir():
		return syscall.EISDIR
	}
	if dst.IsDir() {
		kids, err := d.kdfs.ListDir.Execute(ctx, dst.ID)
		if err != nil {
			return toErrno(err)
		}
		if len(kids) > 0 {
			return syscall.ENOTEMPTY
		}
	}
	if err := d.kdfs.DeleteEntry.Execute(ctx, dst.ID, d.folderID); err != nil {
		slog.Warn("rename: delete target failed", "file", dst.ID, "err", err)
		return toErrno(err)
	}
	return 0
}
