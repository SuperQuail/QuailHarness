package local

import (
	"errors"
	"os"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestManagementRunner(t *testing.T) {
	ctx := t.Context()
	r, main, child := treeFixture(t)
	ref := child.Workspace
	active := &job{owner: r.owner(child), done: make(chan struct{})}
	r.jobs["active"] = active
	if err := r.RemoveWorktree(ctx, ref); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if err := r.SetWorktreeArchived(ctx, ref, true); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	close(active.done)
	delete(r.jobs, "active")
	if err := r.SetWorktreeKept(ctx, ref, true); err != nil {
		t.Fatal(err)
	}
	if err := r.SetWorktreeArchived(ctx, ref, true); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := New(Config{Root: main.Root, Worktrees: true, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	rows, err := r.ListWorktrees(ctx)
	if err != nil || len(rows) != 2 || rows[1].Ref != ref || !rows[1].Archived || !rows[1].Kept {
		t.Fatal(rows, err)
	}
	if err := r.SetWorktreeKept(ctx, ref, false); err != nil {
		t.Fatal(err)
	}
	if archived, err := r.WorktreeArchived(ctx, ref); err != nil || !archived {
		t.Fatal(archived, err)
	}
	if err := r.RemoveWorktree(ctx, ref); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := r.Run(ctx, treeWrite(child, "blocked")); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("archived write: %v", err)
	}
	r.worktreeOps.RLock()
	err = r.RemoveWorktree(ctx, ref)
	r.worktreeOps.RUnlock()
	if !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	release, _, err := r.lockDirectory(child.Root)
	if err != nil {
		t.Fatal(err)
	}
	err = r.SetWorktreeArchived(ctx, ref, false)
	release()
	if !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if err := r.SetWorktreeArchived(ctx, ref, false); err != nil {
		t.Fatal(err)
	}
	if err := r.ValidateWorkspace(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveWorktree(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(child.Root); !errors.Is(err, os.ErrNotExist) || r.checkouts[ref] != nil {
		t.Fatal("workspace or checkout handle survived removal", err)
	}
	if err := r.ValidateWorkspace(ctx, ref); err == nil {
		t.Fatal("stale workspace resolved")
	}
}

func TestManagementRequiresGitOptIn(t *testing.T) {
	r, err := New(Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := t.Context()
	ref := core.WorkspaceRef{}
	_, listErr := r.ListWorktrees(ctx)
	_, recoverErr := r.RecoverWorktrees(ctx)
	_, queryErr := r.WorktreeArchived(ctx, ref)
	for _, err := range []error{listErr, recoverErr, queryErr, r.SetWorktreeKept(ctx, ref, true), r.SetWorktreeArchived(ctx, ref, true), r.RemoveWorktree(ctx, ref)} {
		if !errors.Is(err, core.ErrUnsupported) {
			t.Fatal(err)
		}
	}
}
