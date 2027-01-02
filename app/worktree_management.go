package app

import (
	"context"
	"errors"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type worktreeManager interface {
	ListWorktrees(context.Context) ([]local.WorktreeInfo, error)
	RecoverWorktrees(context.Context) ([]local.WorktreeInfo, error)
	SetWorktreeKept(context.Context, core.WorkspaceRef, bool) error
	SetWorktreeArchived(context.Context, core.WorkspaceRef, bool) error
	WorktreeArchived(context.Context, core.WorkspaceRef) (bool, error)
	RemoveWorktree(context.Context, core.WorkspaceRef) error
}

func (e *Engine) manager() (worktreeManager, error) {
	m, ok := e.worktrees.(worktreeManager)
	if !ok {
		return nil, core.ErrUnsupported
	}
	return m, nil
}

func (e *Engine) ListWorktrees(ctx context.Context) ([]local.WorktreeInfo, error) {
	m, err := e.manager()
	if err != nil {
		return nil, err
	}
	return m.ListWorktrees(ctx)
}

// Store reservations cover other engines sharing the same DataDir. A successful
// removal leaves a version-specific tombstone for already resolved spawn requests.
const workspaceGuards = "workspace_guards"

func workspaceVersion(ref core.WorkspaceRef) string { return "version/" + digest(raw(ref)) }
func checkWorkspaceAdmission(tx Reader, ref core.WorkspaceRef) error {
	for _, key := range []string{"*", ref.ID, workspaceVersion(ref)} {
		_, err := tx.Get(workspaceGuards, key)
		if err == nil {
			return core.ErrBusy
		}
		if !errors.Is(err, core.ErrNotFound) {
			return err
		}
	}
	return nil
}

func (e *Engine) reserveTree(ctx context.Context, key string) error {
	return e.update(ctx, func(tx Transaction) error {
		guards, err := tx.List(workspaceGuards)
		if err != nil {
			return err
		}
		for k := range guards {
			if k == key || k == "*" || key == "*" && !strings.HasPrefix(k, "version/") {
				return core.ErrBusy
			}
		}
		leases, err := rows[ExecutionLease](tx, "leases")
		if err != nil {
			return err
		}
		for _, l := range leases {
			if l.RevokedAt == nil && (l.ResourceRef == key || key == "*" && !strings.HasPrefix(l.ResourceRef, "task/")) {
				return core.ErrBusy
			}
		}
		owner := ""
		if e.owner != nil {
			owner = e.owner.ID
		}
		return put(tx, workspaceGuards, key, owner)
	})
}

func (e *Engine) finishTree(ctx context.Context, key string, ref core.WorkspaceRef, state string) error {
	return e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		if err := tx.Delete(workspaceGuards, key); err != nil {
			return err
		}
		switch state {
		case "archived", "removed":
			return put(tx, workspaceGuards, workspaceVersion(ref), state)
		case "restored":
			return tx.Delete(workspaceGuards, workspaceVersion(ref))
		}
		return nil
	})
}

// Reclaim only reservations whose process lock is demonstrably gone. The
// lock probe is filesystem I/O and must happen outside the state transaction.
func (e *Engine) recoverTreeGuards(ctx context.Context) error {
	if e.owner == nil {
		return nil
	}
	var guards map[string][]byte
	if err := e.store.View(ctx, func(tx Reader) error { var err error; guards, err = tx.List(workspaceGuards); return err }); err != nil {
		return err
	}
	for key, data := range guards {
		if strings.HasPrefix(key, "version/") {
			continue
		}
		var id string
		if err := decode(data, &id); err != nil {
			return err
		}
		if id == "" || id == e.owner.ID {
			continue
		}
		alive, err := e.owner.Alive(id)
		if err != nil {
			return err
		}
		if alive {
			continue
		}
		if err = e.update(ctx, func(tx Transaction) error {
			current, err := get[string](tx, workspaceGuards, key)
			if errors.Is(err, core.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if current != id {
				return nil
			}
			return tx.Delete(workspaceGuards, key)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) RecoverWorktrees(ctx context.Context) ([]local.WorktreeInfo, error) {
	m, err := e.manager()
	if err != nil {
		return nil, err
	}
	if err = e.recoverTreeGuards(ctx); err != nil {
		return nil, err
	}
	if err = e.reserveTree(ctx, "*"); err != nil {
		return nil, err
	}
	out, err := m.RecoverWorktrees(ctx)
	return out, errors.Join(err, e.finishTree(ctx, "*", core.WorkspaceRef{}, ""))
}

func (e *Engine) manageTree(ctx context.Context, ref core.WorkspaceRef, state string, fn func(worktreeManager) error) error {
	m, err := e.manager()
	if err != nil {
		return err
	}
	if ref.ID == "" || ref.Version == "" || ref.NodeID != "" || strings.ContainsAny(ref.ID, "*/\\") {
		return core.ErrInvalid
	}
	if err = e.reserveTree(ctx, ref.ID); err != nil {
		return err
	}
	if err = fn(m); err != nil {
		state = ""
	}
	return errors.Join(err, e.finishTree(ctx, ref.ID, ref, state))
}

func (e *Engine) SetWorktreeKept(ctx context.Context, ref core.WorkspaceRef, keep bool) error {
	return e.manageTree(ctx, ref, "", func(m worktreeManager) error { return m.SetWorktreeKept(ctx, ref, keep) })
}
func (e *Engine) SetWorktreeArchived(ctx context.Context, ref core.WorkspaceRef, archive bool) error {
	state := "restored"
	if archive {
		state = "archived"
	}
	return e.manageTree(ctx, ref, state, func(m worktreeManager) error { return m.SetWorktreeArchived(ctx, ref, archive) })
}
func (e *Engine) RemoveWorktree(ctx context.Context, ref core.WorkspaceRef) error {
	return e.manageTree(ctx, ref, "removed", func(m worktreeManager) error {
		archived, err := m.WorktreeArchived(ctx, ref)
		if err != nil {
			return err
		}
		if archived {
			return core.ErrConflict
		}
		return m.RemoveWorktree(ctx, ref)
	})
}
