package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
)

// WorktreeRunner is an opt-in host capability. Only the runner resolves paths
// or touches Git. The model can select isolation, never an ID or directory.
type WorktreeRunner interface {
	WorkspaceRunner
	WorktreesEnabled() bool
	WorkspaceRoot(context.Context, core.WorkspaceRef) (string, error)
	WorkspaceBase(context.Context, core.WorkspaceRef) (string, error)
	CreateWorkspace(ctx context.Context, id, base string) (core.WorkspaceRef, error)
}

func (e *Engine) configureWorktrees(ctx context.Context) error {
	r, ok := e.cfg.Runner.(WorktreeRunner)
	if !ok || !r.WorktreesEnabled() {
		return nil
	}
	if e.cfg.Policy == nil {
		return fmt.Errorf("%w: worktrees require a host policy", core.ErrUnsupported)
	}
	root, err := r.WorkspaceRoot(ctx, core.WorkspaceRef{})
	if err != nil {
		return err
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return core.ErrInvalid
	}
	if e.cfg.Root != "" {
		want, err := filepath.Abs(e.cfg.Root)
		if err != nil {
			return err
		}
		want, err = filepath.EvalSymlinks(want)
		if err != nil || want != root {
			return fmt.Errorf("%w: runner and engine roots differ", core.ErrConflict)
		}
	}
	e.cfg.Root, e.worktrees = root, r
	e.provision = make(chan struct{}, 1)
	return nil
}

// The pinned path is used inside transactions, including approval snapshots.
// All live checks are outside the store, with a final check by the runner.
func (t taskRow) root(primary string) string {
	if t.WorkspacePath != "" {
		return t.WorkspacePath
	}
	return primary
}

func (e *Engine) resolveWorkspace(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	if e.worktrees == nil {
		return "", e.validateWorkspace(ctx, ref)
	}
	if strings.TrimSpace(ref.ID) == "" || strings.TrimSpace(ref.Version) == "" {
		return "", core.ErrInvalid
	}
	root, err := e.worktrees.WorkspaceRoot(ctx, ref)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == e.cfg.Root {
		return "", core.ErrDenied
	}
	return root, nil
}

// errProvision rolls back the admission probe, including any one-use grant.
// The same mutation runs again after checkout, with fresh policy, parent,
// lease, concurrency, budget and request-key checks before launching a child.
var errProvision = errors.New("workspace allocation required")

type childWorkspace struct {
	parent   taskRow
	role     string
	base     string
	ref      core.WorkspaceRef
	path     string
	initial  string
	reserved string
}

func (w *childWorkspace) create(ctx context.Context, e *Engine) error {
	if err := e.validateAttempt(ctx, w.parent); err != nil {
		return err
	}
	w.base = w.parent.DelegationBase
	var err error
	if w.base == "" {
		w.base, err = e.worktrees.WorkspaceBase(ctx, w.parent.Workspace)
		if err != nil {
			return err
		}
		if w.base == "" {
			return core.ErrConflict
		}
	}
	if err = w.pinBaseline(ctx, e); err != nil {
		return err
	}
	// Never derive a path from a prompt, model output or idempotency key.
	label := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(w.role))
	label = strings.Trim(label[:min(24, len(label))], "-")
	if label == "" || label[0] < 'a' || label[0] > 'z' {
		label = "agent"
	}
	id := label + "-" + uid()[:12]
	// Keep the new checkout private until the child lease is committed.
	if err = e.reserveTree(ctx, id); err != nil {
		return err
	}
	w.reserved = id
	w.ref, err = e.worktrees.CreateWorkspace(ctx, id, w.base)
	if err != nil {
		return err
	}
	if w.ref.ID != id || w.ref == w.parent.Workspace {
		return core.ErrConflict
	}
	w.path, err = e.resolveWorkspace(ctx, w.ref)
	if err != nil {
		return err
	}
	if w.path == w.parent.WorkspacePath {
		return core.ErrConflict
	}
	if id := w.parent.DelegationBaseline; id != "" {
		if err := e.worktrees.(baselineRunner).ReplayBaseline(ctx, w.ref, id); err != nil {
			return fmt.Errorf("%w (retained workspace %s)", err, w.ref.ID)
		}
		if e.cfg.GitTools {
			snapshot, err := e.worktrees.(baselineSnapshots).CaptureCheckpoint(ctx, w.ref)
			if err != nil {
				return fmt.Errorf("%w (retained workspace %s)", err, w.ref.ID)
			}
			if snapshot.ID == "" {
				return core.ErrConflict
			}
			w.initial = snapshot.ID
		}
	}
	return nil
}

func (e *Engine) spawnDefinition(def core.ToolDef, mode core.AccessMode) (core.ToolDef, error) {
	if e.worktrees == nil || mode == core.ReadOnly || def.Ref.Name != "agent_spawn" {
		return def, nil
	}
	var schema map[string]any
	if err := decode(def.Schema, &schema); err != nil {
		return core.ToolDef{}, err
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return core.ToolDef{}, core.ErrInvalid
	}
	description := "Use read_only to inspect or isolated to edit separately."
	if e.cfg.InheritBaseline != nil {
		description += " Siblings share the first snapshot of selected changes."
	} else {
		description += " Git uses committed files. Copies use a snapshot."
	}
	props["isolation"] = map[string]any{"type": "string", "enum": []string{"read_only", "isolated"}, "description": description}
	def.Schema = raw(schema)
	return def, nil
}
