package app

import (
	"context"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type baselineRunner interface {
	CaptureBaseline(context.Context, core.WorkspaceRef, string, local.BaselineOptions) (local.Baseline, error)
	ReplayBaseline(context.Context, core.WorkspaceRef, string) error
}

// Pin before checkout so a failed replay cannot cause the next sibling to
// silently capture a different source. Each delegating task owns its own pin.
func (w *childWorkspace) pinBaseline(ctx context.Context, e *Engine) error {
	opts := e.cfg.InheritBaseline
	if opts == nil {
		if w.parent.DelegationBaseline != "" {
			return core.ErrConflict
		}
		return nil
	}
	if strings.HasPrefix(w.base, "snapshot:") {
		return core.ErrUnsupported
	}
	if w.parent.DelegationBase != "" {
		if w.parent.DelegationBaseline == "" {
			return core.ErrConflict
		}
		return nil
	}
	options := *opts
	options.Paths = slices.Clone(opts.Paths)
	b, err := e.worktrees.(baselineRunner).CaptureBaseline(ctx, w.parent.Workspace, w.base, options)
	if err != nil {
		return err
	}
	if b.ID == "" || b.BaseCommit != w.base {
		return core.ErrConflict
	}
	return e.update(ctx, func(tx Transaction) error {
		t, err := get[taskRow](tx, "tasks", w.parent.ID)
		if err != nil {
			return err
		}
		if t.Attempt != w.parent.Attempt || t.Workspace != w.parent.Workspace || t.WorkspacePath != w.parent.WorkspacePath || t.Cancel || t.State != "Running" || t.DelegationBase != "" || t.DelegationBaseline != "" {
			return core.ErrConflict
		}
		if err = e.checkRunOwner(tx, t.RunID); err != nil {
			return err
		}
		if err = checkLease(tx, t); err != nil {
			return err
		}
		t.DelegationBase, t.DelegationBaseline = w.base, b.ID
		w.parent = t
		return put(tx, "tasks", t.ID, t)
	})
}
