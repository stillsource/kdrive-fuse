package contentcache

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stillsource/kdrive-fuse/pkg/service"
)

var _ service.ContentCache = (*DiskCache)(nil)

// cacheObserver receives cache hit/miss and byte-usage events.
// *metrics.Registry satisfies it; nil disables reporting.
type cacheObserver interface {
	CacheHit()
	CacheMiss()
	SetCacheBytes(n int64)
}

// DiskCache stores file content on disk keyed by (fileID, mtime).
// New mtime → new path → old entries are orphaned and reclaimed by the LRU cleanup.
type DiskCache struct {
	dir     string
	maxB    int64
	files   service.FileReader
	obs     cacheObserver
	locks   sync.Map // fileID → *sync.Mutex
	evictMu sync.Mutex
	lock    *os.File // holds the flock on dir; see lockDir
}

// NewDiskCache creates/uses dir to store cached file bodies, capped at maxBytes.
func NewDiskCache(dir string, maxBytes int64, files service.FileReader, obs cacheObserver) (*DiskCache, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("disk cache mkdir: %w", err)
	}
	// The cache holds plain file content. MkdirAll keeps the mode of an
	// existing dir, so close it to other local users. Chmod only when
	// needed: it fails on a private dir owned by someone else.
	st, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("disk cache stat: %w", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("disk cache chmod: %w", err)
		}
	}
	lock, err := lockDir(dir)
	if err != nil {
		return nil, err
	}
	// Partial downloads of a crashed daemon are never evicted: drop them.
	// The lock makes sure no other process is downloading into dir.
	stale, _ := filepath.Glob(filepath.Join(dir, "*_*"+tmpSuffix))
	for _, p := range stale {
		_ = os.Remove(p)
	}
	return &DiskCache{dir: dir, maxB: maxBytes, files: files, obs: obs, lock: lock}, nil
}

// lockDir takes an exclusive lock on dir for the life of the process, so two
// daemons can't share a cache: each would evict or clean up the other's files.
func lockDir(dir string) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("disk cache lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("disk cache %s is in use by another kdrive-fuse: %w", dir, err)
	}
	return f, nil
}

// tmpSuffix marks a download in progress.
const tmpSuffix = ".tmp"

func (c *DiskCache) path(fileID, mtime int64) string {
	return filepath.Join(c.dir, fmt.Sprintf("%d_%d", fileID, mtime))
}

// notifyBytes recomputes the total on-disk size and updates the observer gauge.
func (c *DiskCache) notifyBytes() {
	if c.obs == nil {
		return
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		total += info.Size()
	}
	c.obs.SetCacheBytes(total)
}

// Open returns an *os.File for reading. Downloads and caches it if missing.
// Caller must Close.
func (c *DiskCache) Open(ctx context.Context, fileID, mtime, size int64) (*os.File, error) {
	p := c.path(fileID, mtime)

	lkAny, _ := c.locks.LoadOrStore(fileID, &sync.Mutex{})
	lk := lkAny.(*sync.Mutex)
	lk.Lock()
	defer lk.Unlock()

	if f, err := os.Open(p); err == nil {
		now := time.Now()
		_ = os.Chtimes(p, now, now) // bump atime for LRU
		if c.obs != nil {
			c.obs.CacheHit()
		}
		return f, nil
	}

	if err := c.evictIfNeeded(size); err != nil {
		return nil, err
	}

	if c.obs != nil {
		c.obs.CacheMiss()
	}

	tmp := p + tmpSuffix
	_ = os.Remove(tmp) // stale temp file from a crash: O_EXCL needs a fresh one
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cache create: %w", err)
	}
	rc, err := c.files.DownloadStream(ctx, fileID, 0, 0)
	if err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return nil, err
	}
	if _, err := io.Copy(out, rc); err != nil {
		_ = rc.Close()
		_ = out.Close()
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("cache download: %w", err)
	}
	_ = rc.Close()
	_ = out.Close()
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("cache rename: %w", err)
	}
	c.notifyBytes()
	return os.Open(p)
}

// evictIfNeeded drops the oldest-atime entries until there's room for need bytes.
func (c *DiskCache) evictIfNeeded(need int64) error {
	c.evictMu.Lock()
	defer c.evictMu.Unlock()

	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	type fi struct {
		path  string
		size  int64
		atime int64
	}
	var items []fi
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		total += info.Size()
		if strings.HasSuffix(e.Name(), tmpSuffix) {
			continue // a download in progress: counted, never evicted
		}
		items = append(items, fi{
			path:  filepath.Join(c.dir, e.Name()),
			size:  info.Size(),
			atime: info.ModTime().Unix(),
		})
	}
	if total+need <= c.maxB {
		if c.obs != nil {
			c.obs.SetCacheBytes(total)
		}
		return nil
	}
	sort.Slice(items, func(i, j int) bool { return items[i].atime < items[j].atime })
	for _, it := range items {
		if total+need <= c.maxB {
			break
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
		}
	}
	if c.obs != nil {
		c.obs.SetCacheBytes(total)
	}
	return nil
}
