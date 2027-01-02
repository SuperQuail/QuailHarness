package local

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/checkpoint"
)

type Snapshot = checkpoint.Snapshot
type Change = checkpoint.Change
type ChangePlan = checkpoint.Plan
type Conflict = checkpoint.Conflict

type ChangeSet struct {
	ID, TaskID, RunID, ActionID, Before, After string
	ParallelGroup                              string
	ActionIDs                                  []string
	Workspace                                  core.WorkspaceRef
	Changes                                    []Change
	Tool                                       string
	// Uncertain marks observations without a verified file-tool receipt. Require review before undo.
	Uncertain bool
}

// Keep the management barrier until the last access to a live workspace.
func withCheckpoint[T any](ctx context.Context, r *Runner, ref core.WorkspaceRef, write bool, fn func(*checkpointView) (T, error)) (T, error) {
	var zero T
	if err := r.begin(ctx); err != nil {
		return zero, err
	}
	defer r.workers.Done()
	r, err := r.withPreferences(ctx)
	if err != nil {
		return zero, err
	}
	r.worktreeOps.RLock()
	defer r.worktreeOps.RUnlock()
	if write {
		defer r.statusReads.writing()()
	}
	v, err := r.checkpointView(ctx, ref, write)
	if err != nil {
		return zero, err
	}
	defer v.release()
	return fn(v)
}

func withStore[T any](ctx context.Context, r *Runner, fn func(*checkpoint.Store) (T, error)) (T, error) {
	var zero T
	if err := r.begin(ctx); err != nil {
		return zero, err
	}
	defer r.workers.Done()
	s, err := r.store()
	if err != nil {
		return zero, err
	}
	return fn(s)
}

func (r *Runner) CaptureCheckpoint(ctx context.Context, ref core.WorkspaceRef) (Snapshot, error) {
	return withCheckpoint(ctx, r, ref, false, func(v *checkpointView) (Snapshot, error) { return v.capture(ctx, false, nil, nil) })
}

func (r *Runner) CheckpointChanges(ctx context.Context, before, after string) ([]Change, error) {
	return withStore(ctx, r, func(s *checkpoint.Store) ([]Change, error) { return s.Changes(ctx, before, after) })
}

func (r *Runner) ReadCheckpoint(ctx context.Context, id, path string) ([]byte, error) {
	return withStore(ctx, r, func(s *checkpoint.Store) ([]byte, error) { return s.Read(ctx, id, path) })
}

func (r *Runner) PlanBetween(ctx context.Context, before, after, current string) (ChangePlan, error) {
	return withStore(ctx, r, func(s *checkpoint.Store) (ChangePlan, error) { return s.Plan(ctx, before, after, current) })
}

func (r *Runner) PreviewChange(ctx context.Context, p ChangePlan, resolutions map[string][]byte) (Snapshot, error) {
	return withStore(ctx, r, func(s *checkpoint.Store) (Snapshot, error) { return s.Preview(ctx, p, resolutions) })
}

func (r *Runner) PlanChange(ctx context.Context, ref core.WorkspaceRef, before, after string) (ChangePlan, error) {
	return withCheckpoint(ctx, r, ref, false, func(v *checkpointView) (ChangePlan, error) {
		current, err := v.capture(ctx, true, nil, nil)
		if err != nil {
			return ChangePlan{}, err
		}
		return v.Plan(ctx, before, after, current.ID)
	})
}

func (r *Runner) ApplyChange(ctx context.Context, ref core.WorkspaceRef, p ChangePlan, resolutions map[string][]byte) (Snapshot, error) {
	return withCheckpoint(ctx, r, ref, true, func(v *checkpointView) (Snapshot, error) {
		opts, err := v.options(ctx)
		if err != nil {
			return Snapshot{}, err
		}
		partial, err := v.Partial(p.Current)
		if err != nil {
			return Snapshot{}, err
		}
		if partial {
			opts.AutoLimit = v.autoLimit()
		}
		current, err := v.Capture(ctx, v.root, opts)
		if err != nil {
			return Snapshot{}, err
		}
		if current.ID != p.Current {
			return Snapshot{}, core.ErrConflict
		}
		return v.Apply(ctx, v.root, p, resolutions, opts)
	})
}

func (r *Runner) RecoverCheckpoints(ctx context.Context, ref core.WorkspaceRef) error {
	_, err := withCheckpoint(ctx, r, ref, true, func(v *checkpointView) (struct{}, error) {
		opts, err := v.options(ctx)
		if err != nil {
			return struct{}{}, err
		}
		opts.AutoLimit = v.autoLimit()
		return struct{}{}, v.Recover(ctx, v.root, opts)
	})
	return err
}

func (r *Runner) MaterializeCheckpoint(ctx context.Context, id, emptyRoot string) error {
	_, err := withStore(ctx, r, func(s *checkpoint.Store) (struct{}, error) {
		var zero struct{}
		if emptyRoot == "" {
			return zero, core.ErrInvalid
		}
		abs, err := filepath.Abs(emptyRoot)
		if err != nil {
			return zero, err
		}
		dir, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return zero, err
		}
		if dir != abs || checkpointInside(r.cfg.Root, dir) {
			return zero, core.ErrDenied
		}
		if checkpointInside(r.cfg.StateDir, dir) {
			rel, _ := filepath.Rel(r.cfg.StateDir, dir)
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if !r.cfg.Copies || len(parts) != 3 || parts[0] != "copies" || parts[2] != "root" {
				return zero, core.ErrDenied
			}
			if _, err = os.Lstat(filepath.Join(filepath.Dir(dir), "record.json")); !os.IsNotExist(err) {
				return zero, core.ErrDenied
			}
		}
		release, _, err := r.lockDirectory(dir)
		if err != nil {
			return zero, err
		}
		defer release()
		return zero, s.Materialize(ctx, id, dir)
	})
	return err
}
