package app

import (
	"context"
	"errors"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type blockingRemove struct {
	*local.Runner
	entered, release chan struct{}
}

func (r *blockingRemove) RemoveWorktree(ctx context.Context, ref core.WorkspaceRef) error {
	close(r.entered)
	select {
	case <-r.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return r.Runner.RemoveWorktree(ctx, ref)
}
func TestWorktreeManagementAdmission(t *testing.T) {
	_, runner := gitFixture(t)
	r := &blockingRemove{runner, make(chan struct{}), make(chan struct{})}
	ctx, e, calls := gitTestEngine(t, r, nil)
	run, _ := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "edit"})
	if err != nil {
		t.Fatal(err)
	}
	turn := calls.next(t, ctx, true)
	ref := child.Workspace
	other := mustOpen(t, Config{DataDir: e.cfg.DataDir, Runner: r, Policy: core.AuthorizeFunc(permitForTest)})
	if err = other.RemoveWorktree(ctx, ref); !errors.Is(err, core.ErrBusy) {
		t.Fatal(err)
	}
	if err = other.SetWorktreeArchived(ctx, ref, true); !errors.Is(err, core.ErrBusy) {
		t.Fatal(err)
	}
	turn.answer <- core.Reply{Text: "ok"}
	if _, err = e.Agents().WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	if err = other.SetWorktreeArchived(ctx, ref, true); err != nil {
		t.Fatal(err)
	}
	if err = other.RemoveWorktree(ctx, ref); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if err = other.SetWorktreeArchived(ctx, ref, false); err != nil {
		t.Fatal(err)
	}
	if items, err := other.ListWorktrees(ctx); err != nil || len(items) != 2 {
		t.Fatal(items, err)
	}
	done := make(chan error, 1)
	go func() { done <- other.RemoveWorktree(ctx, ref) }()
	select {
	case <-r.entered:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err = e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "race", Workspace: ref, Isolation: "isolated"})
	close(r.release)
	if !errors.Is(err, core.ErrBusy) {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = r.WorkspaceRoot(ctx, ref); err == nil {
		t.Fatal("removed workspace resolved")
	}
}
