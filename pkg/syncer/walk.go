package syncer

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/remoteindex"
)

// prunedDirs are directory names skipped during a local walk: the digiKam trash
// and the culling staging folder, neither of which is part of the archive.
var prunedDirs = map[string]bool{".dtrash": true, "à trier": true}

// partialPrefix starts the name of a file a pull is still downloading. The
// walk skips it: a crash leaves it behind, and a push must not upload it.
const partialPrefix = ".kdrive-partial-"

// WalkLocal walks root and returns every regular file as a LocalFile with its
// path relative to root (slash-separated), size, and mtime (Unix seconds). The
// .dtrash and "à trier" directories are pruned.
func WalkLocal(root string) ([]LocalFile, error) {
	var files []LocalFile
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && prunedDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), partialPrefix) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, LocalFile{
			Rel:   filepath.ToSlash(rel),
			Size:  info.Size(),
			Mtime: info.ModTime().Unix(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// buildIndex is remoteindex.Build without the files under prunedDirs. Both
// sides must skip the same folders: a pulled file the local walk then ignores
// would look deleted locally, and the next push would delete it on kDrive.
func buildIndex(ctx context.Context, l remoteindex.Lister, rootID int64) (map[string]remoteindex.Entry, error) {
	idx, err := remoteindex.Build(ctx, l, rootID)
	if err != nil {
		return nil, err
	}
	for rel := range idx {
		dirs := strings.Split(rel, "/")
		for _, d := range dirs[:len(dirs)-1] {
			if prunedDirs[d] {
				delete(idx, rel)
				break
			}
		}
	}
	return idx, nil
}
