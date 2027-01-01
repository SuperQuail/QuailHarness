package core

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// A move or patch reserves all paths at once. Never wait while holding a
// subset of them. Ancestors are shared until a writer targets one directly.
var localWrites struct {
	sync.Mutex
	active  map[string]int // -1 writer, positive number of descendant writers
	changed chan struct{}
}

func lockLocalTargets(ctx context.Context, root string, input fileArgs) (func(), error) {
	keys := map[string]bool{}
	add := func(p string) error {
		if p == "" || p == "." {
			return nil
		}
		if !localPath(p) {
			return ErrDenied
		}
		full := filepath.Join(root, p)
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			full = strings.ToLower(full)
		}
		keys[full] = true
		for q := filepath.Dir(full); q != filepath.Dir(q); q = filepath.Dir(q) {
			if _, seen := keys[q]; seen {
				break
			}
			keys[q] = false
		}
		return nil
	}
	for _, p := range []string{input.Path, input.From, input.To} {
		if err := add(p); err != nil {
			return nil, err
		}
	}
	for p := range input.Baselines {
		if err := add(p); err != nil {
			return nil, err
		}
	}
	w := &localWrites
	for {
		w.Lock()
		if w.active == nil {
			w.active = make(map[string]int)
			w.changed = make(chan struct{})
		}
		var wait chan struct{}
		for key, write := range keys {
			if current := w.active[key]; current < 0 || write && current != 0 {
				wait = w.changed
				break
			}
		}
		if wait == nil {
			for key, write := range keys {
				if write {
					w.active[key] = -1
				} else {
					w.active[key]++
				}
			}
			w.Unlock()
			break
		}
		w.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wait:
		}
	}
	return func() {
		w.Lock()
		defer w.Unlock()
		for key := range keys {
			if w.active[key] <= 1 {
				delete(w.active, key)
			} else {
				w.active[key]--
			}
		}
		close(w.changed)
		w.changed = make(chan struct{})
	}, nil
}
