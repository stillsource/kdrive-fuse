package di

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/stillsource/kdrive-fuse/pkg/presentation/fuse"
)

// uploadTempPattern matches the working files of open writes.
const uploadTempPattern = fuse.UploadTempPrefix + "*"

// KDriveFS returns the memoized FUSE composition root, delegating use-case
// wiring to fuse.NewKDriveFS over the API client and the content cache.
func (c *Container) KDriveFS() (*fuse.KDriveFS, error) {
	if c.kdfs == nil {
		content, err := c.ContentCache()
		if err != nil {
			return nil, err
		}
		// Write buffers go next to the disk cache, on disk and private (the
		// cache dir is 0700). The buffers a crashed daemon left are dropped;
		// the cache holds a lock on its dir, so no other daemon uses them.
		tempDir := filepath.Join(c.cfg.DiskCacheDir, "uploads")
		if err := os.MkdirAll(tempDir, 0o700); err != nil {
			return nil, fmt.Errorf("upload temp dir: %w", err)
		}
		stale, _ := filepath.Glob(filepath.Join(tempDir, uploadTempPattern))
		for _, p := range stale {
			_ = os.Remove(p)
		}
		c.kdfs = fuse.NewKDriveFS(c.Client().Files, c.cfg.CacheTTL, content, c.cfg.ReadOnly)
		c.kdfs.TempDir = tempDir
		c.kdfs.UploadProgress = c.cfg.UploadProgress
	}
	return c.kdfs, nil
}

// RootNode returns the root directory node for mounting.
func (c *Container) RootNode() (*fuse.DirNode, error) {
	kdfs, err := c.KDriveFS()
	if err != nil {
		return nil, err
	}
	return fuse.NewRootDirNode(kdfs, c.cfg.RootFolderID), nil
}
