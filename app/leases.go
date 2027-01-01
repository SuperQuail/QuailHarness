package app

import (
	"context"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

// WorkspaceRunner must check the lease and workspace version again at the
// point of use. The host owns resource allocation, isolation and cleanup.
type WorkspaceRunner interface {
	core.Runner
	ValidateWorkspace(context.Context, core.WorkspaceRef) error
}

type ExecutionLease struct {
	ID              string          `json:"id"`
	AttemptID       string          `json:"attempt_id"`
	NodeID          string          `json:"node_id"`
	Mode            core.AccessMode `json:"mode"`
	Epoch           int64           `json:"epoch"`
	ResourceRef     string          `json:"resource_ref"`
	ResourceVersion string          `json:"resource_version"`
	ExpiresAt       time.Time       `json:"expires_at"`
	RevokedAt       *time.Time      `json:"revoked_at"`
}

func (e *Engine) Lease(ctx context.Context, taskID string) (out ExecutionLease, err error) {
	err = e.store.View(ctx, func(r Reader) error {
		t, err := get[taskRow](r, "tasks", taskID)
		if err != nil {
			return err
		}
		out, err = get[ExecutionLease](r, "leases", leaseKey(t))
		return err
	})
	return
}

func (e *Engine) validateWorkspace(ctx context.Context, ref core.WorkspaceRef) error {
	runner, ok := e.cfg.Runner.(WorkspaceRunner)
	if !ok || e.cfg.Policy == nil {
		return core.ErrUnsupported
	}
	if strings.TrimSpace(ref.ID) == "" || strings.TrimSpace(ref.Version) == "" {
		return core.ErrInvalid
	}
	return runner.ValidateWorkspace(ctx, ref)
}

func nodeFor(x taskRow) string {
	if x.Workspace.NodeID != "" {
		return x.Workspace.NodeID
	}
	return localNodeID
}

func checkLease(tx Reader, t taskRow) error {
	if t.Role == "" {
		return nil
	}
	l, err := get[ExecutionLease](tx, "leases", leaseKey(t))
	if err != nil {
		return err
	}
	if l.RevokedAt != nil || !now().Before(l.ExpiresAt) || l.AttemptID != attemptKey(t) || l.Epoch != int64(t.Attempt) || l.NodeID != nodeFor(t) {
		return core.ErrDenied
	}
	if w := t.Workspace; w.ID != "" && (l.ResourceRef != w.ID || l.ResourceVersion != w.Version) {
		return core.ErrConflict
	}
	if l.NodeID != localNodeID {
		n, err := get[Node](tx, "nodes", l.NodeID)
		if err != nil {
			return err
		}
		if n.State != "Connected" {
			return core.ErrDenied
		}
	}
	return nil
}

func reserveWorkspace(tx Transaction, t taskRow) error {
	if t.Workspace.NodeID != "" {
		n, err := get[Node](tx, "nodes", t.Workspace.NodeID)
		if err != nil {
			return err
		}
		if n.State != "Connected" {
			return core.ErrDenied
		}
	}
	leases, err := rows[ExecutionLease](tx, "leases")
	if err != nil {
		return err
	}
	node := nodeFor(t)
	attempt := attemptKey(t)
	for _, l := range leases {
		if l.ResourceRef != t.Workspace.ID || l.NodeID != node || l.RevokedAt != nil || l.AttemptID == attempt {
			continue
		}
		if t.Mode != core.ReadOnly || l.Mode != core.ReadOnly {
			return core.ErrBusy
		}
	}
	return nil
}

func (t taskRow) toolContext(root string, mode core.AccessMode, call core.ToolCall, actionID string) core.ToolContext {
	return core.ToolContext{ActionID: actionID, TaskID: t.ID, RunID: t.RunID, Scope: t.Scope, Root: t.root(root), Mode: mode, Call: call, Workspace: t.Workspace, LeaseID: leaseKey(t), LeaseEpoch: int64(t.Attempt)}
}

func (e *Engine) validateAttempt(ctx context.Context, t taskRow) error {
	if r, ok := e.cfg.Runner.(fixedRunner); ok {
		if t.Workspace != (core.WorkspaceRef{}) || t.WorkspacePath != "" {
			return core.ErrDenied
		}
		if err := validateFixedRoot(ctx, r, e.cfg.Root); err != nil {
			return err
		}
	} else if t.Workspace.ID != "" {
		path, err := e.resolveWorkspace(ctx, t.Workspace)
		if err != nil {
			return err
		}
		if path != t.WorkspacePath {
			return core.ErrConflict
		}
	}
	return e.store.View(ctx, func(r Reader) error { return checkLease(r, t) })
}
