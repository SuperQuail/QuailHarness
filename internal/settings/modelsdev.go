package settings

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/superquail/quailharness/internal/providerhttp"
)

const (
	modelsDevURL      = "https://models.dev/api.json"
	modelsDevLimit    = 32 << 20
	modelsDevInterval = 10 * time.Minute
)

//go:generate go run gen_modelsdev.go
//go:embed models.dev.json.gz
var modelsDevSeed []byte

// The seed is immutable and shared across stores, including offline hosts.
// Only decode it if a lookup actually needs it.
var bundledModelsDev = sync.OnceValue(func() *modelIndex {
	r, err := gzip.NewReader(bytes.NewReader(modelsDevSeed))
	if err != nil {
		return nil
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, modelsDevLimit+1))
	if err != nil || len(data) > modelsDevLimit {
		return nil
	}
	return parseModelsDev(data)
})

// One worker owns the network client and validators. Readers only see
// complete indexes, without waiting on the network or taking the store lock.
type modelsDevCache struct {
	file     string
	client   *http.Client
	index    atomic.Pointer[modelIndex]
	etag     string
	modified string
}

func newModelsDevCache(dir string) *modelsDevCache {
	return &modelsDevCache{
		file:   filepath.Join(dir, "models.dev.json"),
		client: providerhttp.NewClient(3 * time.Minute),
	}
}

// EnableModelsDev runs once before publishing the store. Stop the worker
// before releasing the host's data directory lock, including on startup errors.
func (s *Store) EnableModelsDev(life context.Context) func() {
	cache := newModelsDevCache(s.dir)
	s.modelsDev = cache
	ctx, cancel := context.WithCancel(life)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (c *modelsDevCache) get(ctx context.Context) *modelIndex {
	if ctx.Err() != nil {
		return nil
	}
	if c != nil {
		if index := c.index.Load(); index != nil {
			return index
		}
	}
	return bundledModelsDev()
}

// A fresh disk cache keeps the remaining part of its ten-minute interval
// across restarts. Missing, stale or invalid data triggers an immediate refresh.
func (c *modelsDevCache) loadDisk() time.Duration {
	data, ok, err := readFileLimited(c.file, modelsDevLimit)
	if err != nil || !ok {
		return 0
	}
	index := parseModelsDev(data)
	if index == nil {
		return 0
	}
	c.index.Store(index)
	if info, err := os.Lstat(c.file); err == nil {
		if age := time.Since(info.ModTime()); age >= 0 && age < modelsDevInterval {
			return modelsDevInterval - age
		}
	}
	return 0
}

func (c *modelsDevCache) run(ctx context.Context) {
	timer := time.NewTimer(c.loadDisk())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if ctx.Err() != nil {
				return
			}
			// Schedule from the start of the attempt, including on failure.
			timer.Reset(modelsDevInterval)
			c.refresh(ctx)
		}
	}
}

// Only a fixed, public URL is contacted. No provider transport, user key,
// prompt, or local model ID participates in this request.
func (c *modelsDevCache) refresh(ctx context.Context) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsDevURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "QuailHarness")
	if c.etag != "" {
		req.Header.Set("If-None-Match", c.etag)
	} else if c.modified != "" {
		req.Header.Set("If-Modified-Since", c.modified)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength > modelsDevLimit {
		return // Includes 304 Not Modified. Keep both the index and the file.
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, modelsDevLimit+1))
	if err != nil || len(data) > modelsDevLimit || ctx.Err() != nil {
		return
	}
	index := parseModelsDev(data)
	if index == nil || ctx.Err() != nil {
		return
	}
	c.etag = res.Header.Get("ETag")
	c.modified = res.Header.Get("Last-Modified")
	c.index.Store(index)
	// An unwritable cache should not prevent using a valid result in memory.
	_ = writeFileAtomic(c.file, data)
}
