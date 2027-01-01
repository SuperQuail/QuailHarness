package local

import (
	"context"
	"os"
	"time"

	"github.com/superquail/quailharness/core"
)

// Each pinned checkout owns one short-lived index, independent of query text.
// Waiters can cancel while another request is walking. A cancelled walk never
// publishes a partial index, and a later request can retry immediately.
type fileSearchCache struct {
	gate    chan struct{}
	index   *core.LocalFileIndex
	expires time.Time
}

func (c *fileSearchCache) load(ctx context.Context, root *os.Root) (*core.LocalFileIndex, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case c.gate <- struct{}{}:
	}
	defer func() { <-c.gate }()
	if c.index != nil && time.Now().Before(c.expires) {
		return c.index, nil
	}
	c.index = nil
	index, err := core.IndexLocalFiles(ctx, root, ".agents/worktrees", ".git")
	if err != nil {
		return nil, err
	}
	c.index, c.expires = index, time.Now().Add(3*time.Second)
	return index, nil
}

// SearchFiles is a host read on the registered workspace. As with Run, pin
// the runner lifetime and validate the caller's root before using any cache.
func (r *Runner) SearchFiles(ctx context.Context, tc core.ToolContext, query string) (core.FileSearchResult, error) {
	if tc.Mode != core.ReadOnly || tc.Workspace != (core.WorkspaceRef{}) || tc.WorkspaceEscalated || tc.AutomaticRead {
		return core.FileSearchResult{}, core.ErrDenied
	}
	if len(query) > core.MaxFileSearchQueryBytes {
		return core.FileSearchResult{}, core.ErrLimit
	}
	if err := r.begin(ctx); err != nil {
		return core.FileSearchResult{}, err
	}
	defer r.workers.Done()
	r.worktreeOps.RLock()
	defer r.worktreeOps.RUnlock()
	view, err := r.route(ctx, tc)
	if err != nil {
		return core.FileSearchResult{}, err
	}
	index, err := view.fileSearch.load(ctx, view.root)
	if err != nil {
		return core.FileSearchResult{}, err
	}
	return index.Search(ctx, query)
}
