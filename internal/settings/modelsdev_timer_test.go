package settings

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestModelsDevRefreshReplacesIndexWhileIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newModelsDevCache(t.TempDir())
		calls := 0
		c.client.Transport = catalogTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			data := devCatalogFixture
			if calls == 2 {
				data = strings.Replace(data, "131072", "262144", 1)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go c.run(ctx)
		synctest.Wait()
		first := c.index.Load()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		second := c.index.Load()
		if calls != 2 || first == nil || second == nil || first == second {
			t.Fatalf("expected two successful idle refreshes, got %d calls", calls)
		}
		window := func(index *modelIndex) int {
			return *index.providers["deepseek"]["deepseek-flash"].Context
		}
		if window(first) != 131072 || window(second) != 262144 {
			t.Fatal("refreshed limits missing or previous read snapshot was mutated")
		}
	})
}

func TestModelsDevTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		c := newModelsDevCache(dir)
		var calls atomic.Int32
		c.client.Transport = catalogTransport(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go c.run(ctx)
		for i, d := range []time.Duration{0, 10*time.Minute - time.Nanosecond, time.Nanosecond, 10*time.Minute - time.Nanosecond, time.Nanosecond} {
			time.Sleep(d)
			synctest.Wait()
			if want := int32(i/2 + 1); calls.Load() != want {
				t.Fatalf("step %d (+%v): got %d requests, want %d", i, d, calls.Load(), want)
			}
		}
		time.Sleep(6 * time.Minute) // t=26m, past any stale window but before the 30m tick
		for range 100 {
			c.get(t.Context())
		}
		synctest.Wait()
		if entries, err := os.ReadDir(dir); calls.Load() != 3 || err != nil || len(entries) != 0 {
			t.Fatalf("after gets: calls=%d, entries=%v, err=%v; want 3 calls and empty dir", calls.Load(), entries, err)
		}
		cancel()
		time.Sleep(30 * time.Minute)
		synctest.Wait()
		if calls.Load() != 3 {
			t.Fatalf("requests after cancel: %d", calls.Load())
		}

		c2 := newModelsDevCache(t.TempDir())
		inflight := make(chan context.Context, 1)
		c2.client.Transport = catalogTransport(func(r *http.Request) (*http.Response, error) {
			inflight <- r.Context()
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		ctx2, cancel2 := context.WithCancel(t.Context())
		defer cancel2()
		go c2.run(ctx2)
		rc := <-inflight
		cancel2()
		synctest.Wait()
		if rc.Err() != context.Canceled {
			t.Fatalf("in-flight ctx err = %v, want canceled", rc.Err())
		}
	})
}
