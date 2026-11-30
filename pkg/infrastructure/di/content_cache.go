package di

import "github.com/stillsource/kdrive-fuse/pkg/infrastructure/contentcache"

// ContentCache returns the memoized disk-backed content cache. The cache is
// memoized only on success, so a transient failure can be retried.
func (c *Container) ContentCache() (*contentcache.DiskCache, error) {
	if c.content == nil {
		files := c.Client().Files
		var (
			content *contentcache.DiskCache
			err     error
		)
		// A nil *metrics.Registry stored in the observer interface is not a
		// nil interface: the cache would call it and panic. Pass a real nil.
		if c.cfg.Metrics != nil {
			content, err = contentcache.NewDiskCache(c.cfg.DiskCacheDir, c.cfg.DiskCacheBytes, files, c.cfg.Metrics)
		} else {
			content, err = contentcache.NewDiskCache(c.cfg.DiskCacheDir, c.cfg.DiskCacheBytes, files, nil)
		}
		if err != nil {
			return nil, err
		}
		c.content = content
	}
	return c.content, nil
}
