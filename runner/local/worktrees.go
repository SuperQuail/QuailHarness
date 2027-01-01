package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/worktree"
)

type executionOwner struct {
	Workspace   core.WorkspaceRef
	Task, Lease string
	Epoch       int64
}

func (r *Runner) owner(tc core.ToolContext) executionOwner {
	if !r.WorktreesEnabled() {
		return executionOwner{}
	}
	return executionOwner{tc.Workspace, tc.TaskID, tc.LeaseID, tc.LeaseEpoch}
}

// Register before resolving paths so Close cannot release a pinned root in use.
func (r *Runner) begin(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return os.ErrClosed
	}
	r.workers.Add(1)
	return nil
}

func (r *Runner) WorktreesEnabled() bool { return r.cfg.Worktrees || r.cfg.Copies }

func (r *Runner) WorkspaceBase(ctx context.Context, source core.WorkspaceRef) (string, error) {
	if err := r.begin(ctx); err != nil {
		return "", err
	}
	defer r.workers.Done()
	if r.cfg.Copies {
		snapshot, err := r.CaptureCheckpoint(ctx, source)
		if err != nil {
			return "", err
		}
		return copyPrefix + snapshot.ID, nil
	}
	view, err := r.checkout(ctx, source)
	if err != nil {
		return "", err
	}
	return worktree.Base(ctx, view.cfg.Root)
}

func (r *Runner) CreateWorkspace(ctx context.Context, id, base string) (core.WorkspaceRef, error) {
	if err := r.begin(ctx); err != nil {
		return core.WorkspaceRef{}, err
	}
	defer r.workers.Done()
	if _, err := r.checkout(ctx, core.WorkspaceRef{}); err != nil {
		return core.WorkspaceRef{}, err
	}
	if r.cfg.Copies {
		return r.createCopy(ctx, id, base)
	}
	defer r.statusReads.writing()()
	return worktree.Create(ctx, r.cfg.Root, id, base)
}

func (r *Runner) WorkspaceRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	if err := r.begin(ctx); err != nil {
		return "", err
	}
	defer r.workers.Done()
	if ref == (core.WorkspaceRef{}) && !r.WorktreesEnabled() && r.cfg.StateDir != "" {
		return r.directory(".")
	}
	view, err := r.checkout(ctx, ref)
	if err != nil {
		return "", err
	}
	return view.cfg.Root, nil
}

func (r *Runner) ValidateWorkspace(ctx context.Context, ref core.WorkspaceRef) error {
	if ref == (core.WorkspaceRef{}) {
		return core.ErrDenied
	}
	_, err := r.WorkspaceRoot(ctx, ref)
	return err
}

// Resolve on every use, even for a cached checkout. Registration and
// filesystem identity must both still match. Never hold mu across Git calls.
func (r *Runner) checkout(ctx context.Context, ref core.WorkspaceRef) (*Runner, error) {
	if !r.WorktreesEnabled() {
		return nil, core.ErrUnsupported
	}
	if _, err := r.directory("."); err != nil {
		return nil, err
	}
	if ref == (core.WorkspaceRef{}) {
		return r, nil
	}
	if ref.NodeID != "" || strings.TrimSpace(ref.ID) == "" || strings.TrimSpace(ref.Version) == "" {
		return nil, core.ErrDenied
	}
	var path string
	var expected os.FileInfo
	var err error
	if r.cfg.Copies {
		path, expected, err = r.resolveCopy(ref)
	} else {
		path, err = worktree.Resolve(ctx, r.cfg.Root, ref)
	}
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) || path == r.cfg.Root {
		return nil, core.ErrDenied
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, os.ErrClosed
	}
	view := r.checkouts[ref]
	if view == nil {
		cfg := r.cfg
		cfg.Root, cfg.Sandbox = path, true
		// The parent owns the checkpoint store. Opening a view must not
		// initialize another store or run checkpoint recovery.
		view, err = New(Config{Root: path, Sandbox: true})
		if err != nil {
			return nil, err
		}
		if view.cfg.Root != path || os.SameFile(view.identity, r.identity) || expected != nil && !os.SameFile(expected, view.identity) {
			view.root.Close()
			return nil, core.ErrDenied
		}
		view.cfg = cfg
		view.registry = r.registry
		if r.checkouts == nil {
			r.checkouts = make(map[core.WorkspaceRef]*Runner)
		}
		r.checkouts[ref] = view
	}
	if view.cfg.Root != path || expected != nil && !os.SameFile(expected, view.identity) {
		return nil, core.ErrDenied
	}
	if _, err := view.directory("."); err != nil {
		return nil, err
	}
	return view, nil
}

func (r *Runner) route(ctx context.Context, tc core.ToolContext) (*Runner, error) {
	if r.WorktreesEnabled() {
		if !filepath.IsAbs(tc.Root) || strings.TrimSpace(tc.TaskID) == "" || strings.TrimSpace(tc.LeaseID) == "" || tc.LeaseEpoch <= 0 {
			return nil, core.ErrDenied
		}
		view, err := r.checkout(ctx, tc.Workspace)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, os.ErrClosed) {
				return nil, err
			}
			return nil, core.ErrDenied
		}
		if tc.Root != view.cfg.Root {
			return nil, core.ErrDenied
		}
		r = view
	} else if tc.Workspace != (core.WorkspaceRef{}) {
		return nil, core.ErrDenied
	}
	return r, r.validateContext(ctx, tc)
}
