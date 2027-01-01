package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestFileSearchCacheAndScope(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	for _, p := range []string{".agents/worktrees/copy/hidden", ".git", "ordinary.txt"} {
		name := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := New(Config{Root: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	tc := core.ToolContext{Root: dir, Mode: core.ReadOnly}
	var wg sync.WaitGroup
	for _, q := range []string{"", "ord", "ordy", "TXT"} {
		wg.Go(func() {
			out, err := r.SearchFiles(ctx, tc, q)
			if err != nil || out.Truncated || !slices.Equal(out.Items, []string{"ordinary.txt"}) {
				t.Errorf("%q: %+v %v", q, out, err)
			}
		})
	}
	wg.Wait()
	index := r.fileSearch.index
	if index == nil || len(r.actions) != 0 {
		t.Fatal("missing index or retained tool receipts")
	}
	for _, denied := range []core.ToolContext{
		{Root: t.TempDir(), Mode: core.ReadOnly},
		{Root: dir, Mode: core.WorkspaceWrite},
		{Root: dir, Mode: core.ReadOnly, Workspace: core.WorkspaceRef{ID: "other"}},
		{Root: dir, Mode: core.ReadOnly, AutomaticRead: true},
	} {
		if _, err := r.SearchFiles(ctx, denied, ""); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("cached search accepted %+v: %v", denied, err)
		}
	}
	if out, err := r.SearchFiles(ctx, tc, "otxt"); err != nil || len(out.Items) != 1 || r.fileSearch.index != index {
		t.Fatal("index not reused", out, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	r.fileSearch.expires = time.Time{}
	if out, err := r.SearchFiles(ctx, tc, "new"); err != nil || !slices.Equal(out.Items, []string{"new.go"}) || r.fileSearch.index == index {
		t.Fatal("index not refreshed", out, err)
	}
}

func TestFileSearchWaitingCancellation(t *testing.T) {
	c := fileSearchCache{gate: make(chan struct{}, 1)}
	c.gate <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.load(ctx, nil)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled search blocked behind index build")
	}
}
