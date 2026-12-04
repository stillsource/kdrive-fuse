package fuse

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

// defaultStreamMinSize is the size from which a read streams the file instead
// of caching it whole: a video starts at once, and does not evict the cache.
const defaultStreamMinSize = 64 << 20

// window is how many recent bytes a stream keeps: the kernel read-ahead does
// not always arrive in order, and a read slightly behind or ahead of the
// stream must not reopen it.
const window = 2 << 20

// streamHandle serves reads from one HTTP stream. It keeps the last bytes it
// read in buf, which holds the file from winStart to pos. A read outside that
// range, or more than a window ahead, reopens the stream at its offset.
type streamHandle struct {
	kdfs *KDriveFS
	info domain.FileInfo

	mu       sync.Mutex
	rc       io.ReadCloser
	buf      []byte
	winStart int64
	pos      int64
}

var _ fs.FileReader = (*streamHandle)(nil)
var _ fs.FileReleaser = (*streamHandle)(nil)

func (h *streamHandle) Read(_ context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if off >= h.info.Size {
		return fuse.ReadResultData(nil), 0
	}
	n, err := h.readAt(dest, off)
	if err != nil {
		// The stream may have timed out while idle (a paused video): retry
		// once on a fresh one.
		h.closeLocked()
		n, err = h.readAt(dest, off)
	}
	if err != nil {
		slog.Warn("stream read", "id", h.info.ID, "off", off, "err", err)
		h.closeLocked()
		return nil, syscall.EIO
	}
	return fuse.ReadResultData(dest[:n]), 0
}

// readAt fills dest from off, reusing the open stream when it can.
func (h *streamHandle) readAt(dest []byte, off int64) (int, error) {
	end := min(off+int64(len(dest)), h.info.Size)
	if h.rc == nil || off < h.winStart || off > h.pos+window {
		h.closeLocked()
		// The stream outlives this request, so it gets its own context.
		rc, err := h.kdfs.StreamFile.Execute(context.Background(), h.info.ID, off)
		if err != nil {
			return 0, err
		}
		h.rc, h.buf, h.winStart, h.pos = rc, h.buf[:0], off, off
	}
	for h.pos < end {
		l := len(h.buf)
		h.buf = slices.Grow(h.buf, int(end-h.pos))
		n, err := io.ReadFull(h.rc, h.buf[l:l+int(end-h.pos)])
		h.buf = h.buf[:l+n]
		h.pos += int64(n)
		// end is within info.Size, so a stream that stops before it was
		// cut, or the file shrank: an error, never an end of file.
		if err != nil {
			return 0, err
		}
	}
	n := copy(dest, h.buf[off-h.winStart:end-h.winStart])
	if drop := int64(len(h.buf)) - window; drop > 0 {
		h.buf = h.buf[drop:]
		h.winStart += drop
	}
	return n, nil
}

func (h *streamHandle) closeLocked() {
	if h.rc != nil {
		_ = h.rc.Close()
		h.rc = nil
	}
	h.buf = nil
}

func (h *streamHandle) Release(_ context.Context) syscall.Errno {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closeLocked()
	return 0
}
