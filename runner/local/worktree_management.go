package local

import (
	"context"
	"fmt"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/worktree"
)

// WorktreeInfo describes one Git checkout or incomplete workspace.
type WorktreeInfo = worktree.Info

func (r *Runner) beginManagement(ctx context.Context) error {
	if !r.cfg.Worktrees {
		return core.ErrUnsupported
	}
	if err := r.begin(ctx); err != nil {
		return err
	}
	if _, err := r.directory("."); err != nil {
		r.workers.Done()
		return err
	}
	return nil
}

func (r *Runner) ListWorktrees(ctx context.Context) ([]WorktreeInfo, error) {
	return r.inspectWorktrees(ctx, false)
}

func (r *Runner) RecoverWorktrees(ctx context.Context) ([]WorktreeInfo, error) {
	return r.inspectWorktrees(ctx, true)
}

func (r *Runner) inspectWorktrees(ctx context.Context, recoverMissing bool) ([]WorktreeInfo, error) {
	if err := r.beginManagement(ctx); err != nil {
		return nil, err
	}
	defer r.workers.Done()
	return worktree.Inspect(ctx, r.cfg.Root, recoverMissing)
}

func (r *Runner) SetWorktreeKept(ctx context.Context, ref core.WorkspaceRef, keep bool) error {
	if err := r.beginManagement(ctx); err != nil {
		return err
	}
	defer r.workers.Done()
	return worktree.SetKept(ctx, r.cfg.Root, ref, keep)
}

func (r *Runner) WorktreeArchived(ctx context.Context, ref core.WorkspaceRef) (bool, error) {
	if err := r.beginManagement(ctx); err != nil {
		return false, err
	}
	defer r.workers.Done()
	return worktree.Archived(ctx, r.cfg.Root, ref)
}

// SetWorktreeArchived preserves the checkout in place, independently of Keep.
func (r *Runner) SetWorktreeArchived(ctx context.Context, ref core.WorkspaceRef, archived bool) error {
	if err := r.beginManagement(ctx); err != nil {
		return err
	}
	defer r.workers.Done()
	if !r.worktreeOps.TryLock() {
		return core.ErrConflict
	}
	defer r.worktreeOps.Unlock()
	release, err := r.lockIdleWorktree(ctx, ref)
	if err != nil {
		return err
	}
	defer release()
	return worktree.SetArchived(ctx, r.cfg.Root, ref, archived)
}

func (r *Runner) RemoveWorktree(ctx context.Context, ref core.WorkspaceRef) error {
	if err := r.beginManagement(ctx); err != nil {
		return err
	}
	defer r.workers.Done()
	if !r.worktreeOps.TryLock() {
		return core.ErrConflict
	}
	defer r.worktreeOps.Unlock()
	release, err := r.lockIdleWorktree(ctx, ref)
	if err != nil {
		return err
	}
	defer release()
	return worktree.Remove(ctx, r.cfg.Root, ref, func() error { return r.idleWorktree(ref, true) })
}

// Acquire the same directory lock as checkpoint writers before taking the
// repository lock, so a job in another Runner cannot race the final checks.
func (r *Runner) lockIdleWorktree(ctx context.Context, ref core.WorkspaceRef) (func(), error) {
	if err := r.idleWorktree(ref, false); err != nil {
		return nil, err
	}
	if r.cfg.StateDir == "" {
		return func() {}, nil
	}
	if _, err := r.store(); err != nil {
		return nil, err
	}
	path, err := worktree.Resolve(ctx, r.cfg.Root, ref)
	if err != nil {
		return nil, err
	}
	release, _, err := r.lockDirectory(path)
	return release, err
}

func (r *Runner) idleWorktree(ref core.WorkspaceRef, evict bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range r.jobs {
		if j.owner.Workspace != ref {
			continue
		}
		select {
		case <-j.done:
			if j.unknown() {
				return core.ErrOutcomeUnknown
			}
		default:
			return fmt.Errorf("%w: workspace has an active job", core.ErrConflict)
		}
	}
	// The view shares our registry. Close only its pinned directory.
	if view := r.checkouts[ref]; evict && view != nil {
		if _, err := view.directory("."); err != nil {
			return err
		}
		delete(r.checkouts, ref)
		return view.root.Close()
	}
	return nil
}
