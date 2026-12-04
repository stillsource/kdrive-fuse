package listingcache

import (
	"sync"
	"time"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
	"github.com/stillsource/kdrive-fuse/pkg/service"
)

var _ service.ListingCache = (*DirCache)(nil)

type dirEntry struct {
	files   []domain.FileInfo
	expires time.Time
}

// DirCache is a TTL cache for directory listings keyed by folder ID.
type DirCache struct {
	mu        sync.Mutex
	entries   map[int64]dirEntry
	ttl       time.Duration
	lastSweep time.Time
}

func NewDirCache(ttl time.Duration) *DirCache {
	return &DirCache{
		entries: make(map[int64]dirEntry),
		ttl:     ttl,
	}
}

func (c *DirCache) Get(folderID int64) ([]domain.FileInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[folderID]
	if !ok || time.Now().After(e.expires) {
		return nil, false
	}
	return e.files, true
}

func (c *DirCache) Set(folderID int64, files []domain.FileInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	// Drop the expired entries, at most once per TTL: a folder listed once and
	// never again would stay in memory for the life of the daemon.
	if now.Sub(c.lastSweep) >= c.ttl {
		for id, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, id)
			}
		}
		c.lastSweep = now
	}
	c.entries[folderID] = dirEntry{files: files, expires: now.Add(c.ttl)}
}

func (c *DirCache) Invalidate(folderID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, folderID)
}
