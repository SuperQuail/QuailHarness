package checkpoint

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// Cache is a bounded, in-memory hint for automatic observations of a single
// checkout. Never consult it during confirmation, restore, or recovery.
type Cache struct {
	mu         sync.Mutex
	nextMu     sync.Mutex
	largeFile  sync.Mutex
	last, next map[string]cached
	cutoff     int64
}

type cached struct {
	info   os.FileInfo
	change int64
	hash   string
}

const maxCachedFiles = 50_000

func (c *Cache) begin() {
	c.next = make(map[string]cached, len(c.last))
	// Do not reuse entries from the last two seconds. An edit and an
	// observation can share a tick on filesystems with coarse timestamps.
	c.cutoff = time.Now().Add(-2 * time.Second).UnixNano()
}

func (c *Cache) end(err error) {
	if err == nil {
		c.last = c.next
	}
	c.next = nil
}

// The previous generation is immutable during a scan. Publish the new
// generation only once every worker has completed successfully.
func (c *Cache) remember(p string, item cached) {
	c.nextMu.Lock()
	if len(c.next) < maxCachedFiles {
		c.next[p] = item
	}
	c.nextMu.Unlock()
}

func (w *workspace) cachedFile(p string, info os.FileInfo) (string, error) {
	f, err := w.root.Open(p)
	if err != nil {
		return w.readFailure(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return w.readFailure(err)
	}
	if !os.SameFile(st, info) || !st.Mode().IsRegular() || st.Size() != info.Size() ||
		st.Size() < 0 || st.Size() > MaxFileBytes || st.Mode() != info.Mode() {
		return "", fmt.Errorf("file changed during open: %s", p)
	}
	c := w.opts.Cache
	change := changeTime(f, st)
	stable := change > 0 && change < c.cutoff && st.ModTime().UnixNano() < c.cutoff
	if old, ok := c.last[p]; ok && stable && old.change == change && old.info.Size() == st.Size() &&
		old.info.Mode() == st.Mode() && old.info.ModTime().Equal(st.ModTime()) && os.SameFile(old.info, st) {
		obj, err := w.objects.Lstat("blob-" + old.hash)
		if err == nil {
			if !obj.Mode().IsRegular() || obj.Size() != st.Size() {
				return "", fmt.Errorf("invalid cached checkpoint object %s", old.hash)
			}
			c.remember(p, old)
			return old.hash, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	// Keep at most one large file in memory per checkout. Small files
	// can overlap their reads and durable writes with other workers.
	if st.Size() > 1<<20 {
		c.largeFile.Lock()
		defer c.largeFile.Unlock()
	}
	data, err := readSize(f, p, st.Size())
	if err != nil {
		return w.readFailure(err)
	}
	end, err := f.Stat()
	if err != nil {
		return w.readFailure(err)
	}
	if end.Size() != st.Size() || !end.ModTime().Equal(st.ModTime()) ||
		end.Mode() != st.Mode() || change != changeTime(f, end) {
		return "", fmt.Errorf("file changed during capture: %s", p)
	}
	hash, err := putObject(w.objects, "blob-", data)
	if err == nil && stable {
		c.remember(p, cached{st, change, hash})
	}
	return hash, err
}
