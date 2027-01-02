package app

import (
	"context"
	"path"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// A host-supplied fixed runner owns one target directory. Identity must be
// stable across reconnects and distinguish different targets at the same path.
type fixedRunner interface {
	WorkspaceRunner
	Root() string
	Identity() string
	WorkspaceRoot(context.Context, core.WorkspaceRef) (string, error)
}

func validateFixedRoot(ctx context.Context, r fixedRunner, root string) error {
	if !path.IsAbs(root) || path.Clean(root) != root || strings.ContainsAny(root, "\\\x00") || strings.TrimSpace(r.Identity()) == "" {
		return core.ErrInvalid
	}
	if r.Root() != root {
		return core.ErrConflict
	}
	var main core.WorkspaceRef
	if err := r.ValidateWorkspace(ctx, main); err != nil {
		return err
	}
	resolved, err := r.WorkspaceRoot(ctx, main)
	if err != nil {
		return err
	}
	if resolved != root {
		return core.ErrConflict
	}
	return nil
}

type checkpointReader interface {
	ReadCheckpoint(context.Context, string, string) ([]byte, error)
}

type checkpointPlanner interface {
	checkpointReader
	PlanBetween(context.Context, string, string, string) (local.ChangePlan, error)
	PreviewChange(context.Context, local.ChangePlan, map[string][]byte) (local.Snapshot, error)
}

type checkpointRunner interface {
	core.Runner
	checkpointPlanner
	CaptureCheckpoint(context.Context, core.WorkspaceRef) (local.Snapshot, error)
	CheckpointChanges(context.Context, string, string) ([]local.Change, error)
	ChangeSets(context.Context, core.WorkspaceRef) ([]local.ChangeSet, error)
	ApplyChange(context.Context, core.WorkspaceRef, local.ChangePlan, map[string][]byte) (local.Snapshot, error)
}

// Keep the root and identity used for authorization, locking and journaling
// together. Never resolve a target path on the host.
type checkpointBinding struct {
	checkpointRunner
	root, identity string
}

func (e *Engine) bindCheckpoint(ctx context.Context) (*checkpointBinding, error) {
	r, ok := e.cfg.Runner.(checkpointRunner)
	if !ok {
		return nil, core.ErrUnsupported
	}
	if e.cfg.Root == "" {
		return nil, core.ErrDenied
	}
	if fixed, ok := r.(fixedRunner); ok {
		if err := validateFixedRoot(ctx, fixed, e.cfg.Root); err != nil {
			return nil, err
		}
		return &checkpointBinding{r, e.cfg.Root, fixed.Identity()}, nil
	}
	localRunner, ok := r.(*local.Runner)
	if !ok || localRunner == nil {
		return nil, core.ErrUnsupported
	}
	root, err := filepath.Abs(e.cfg.Root)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	main, err := localRunner.WorkspaceRoot(ctx, core.WorkspaceRef{})
	if err != nil {
		return nil, err
	}
	if root != main {
		return nil, core.ErrDenied
	}
	return &checkpointBinding{r, root, ""}, nil
}

func (b *checkpointBinding) key(ref core.WorkspaceRef) string {
	if b.identity != "" {
		return digest(raw([]any{"remote", b.identity, b.root, ref}))
	}
	return digest(raw([]any{b.root, ref}))
}
