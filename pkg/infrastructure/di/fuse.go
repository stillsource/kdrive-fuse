package di

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/stillsource/kdrive-fuse/pkg/presentation/fuse"
)

// KDriveFS returns the memoized FUSE composition root, delegating use-case
// wiring to fuse.NewKDriveFS over the API client and the content cache.
func (c *Container) KDriveFS() (*fuse.KDriveFS, error) {
	if c.kdfs == nil {
		content, err := c.ContentCache()
		if err != nil {
			return nil, err
		}
		// Write buffers go next to the disk cache, on disk and private (the
		// cache dir is 0700). Leftovers of a crashed daemon are dropped.
		// shortcut: assumes one daemon per cache dir, as the cache itself does.
		tempDir := filepath.Join(c.cfg.DiskCacheDir, "uploads")
		_ = os.RemoveAll(tempDir)
		if err := os.Mkdir(tempDir, 0o700); err != nil {
			return nil, fmt.Errorf("upload temp dir: %w", err)
		}
		c.kdfs = fuse.NewKDriveFS(c.Client().Files, c.cfg.CacheTTL, content, c.cfg.ReadOnly)
		c.kdfs.TempDir = tempDir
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
