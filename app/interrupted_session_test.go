package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Discarding a prior unknown job requires its local owner to have exited.
// A new successful turn cannot silently clear the old outcome.
func TestDepartedJobExplicitCleanup(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	cfg := Config{Root: t.TempDir(), DataDir: t.TempDir(), Mode: core.FullAccess, Toolset: toolset.Only("exec_command"),
		Model: core.ModelFunc(func(_ context.Context, _ core.Request) (core.Reply, error) {
			calls.Add(1)
			return core.Reply{Text: "answer"}, nil
		}), Runner: &workspaceTestRunner{verdict: "allow"}}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "test"})
	first, err := s.Chat(ctx, "first")
	if err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	next, err := s.Chat(ctx, "second")
	if err != nil || next.State != "Succeeded" {
		t.Fatal(next, err)
	}
	launch, _ := core.BuiltinTool("exec_command")
	err = e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", first.RunID)
		if err != nil {
			return err
		}
		tk, err := get[taskRow](tx, "tasks", r.TaskID)
		if err != nil {
			return err
		}
		r.State, tk.State = "Unknown", "Unknown"
		if err = put(tx, "runs", r.ID, r); err != nil {
			return err
		}
		if err = put(tx, "tasks", tk.ID, tk); err != nil {
			return err
		}
		c := callRow{RunID: r.ID, TaskID: tk.ID, Call: core.ToolCall{Tool: launch.Ref}, Result: core.ToolResult{CallID: "launch", ActionID: "launch", State: "Succeeded"}, Effect: true, EffectState: "Succeeded"}
		if err := put(tx, "tool_calls", c.Result.CallID, c); err != nil {
			return err
		}
		return put(tx, "jobs", "job", jobRow{ID: "job", CallID: c.Result.CallID, NodeID: localNodeID, OwnerID: e.owner.ID, Managed: true, State: "Unknown", ProcessRef: "original"})
	})
	if err != nil {
		t.Fatal(err)
	}
	peer := mustOpen(t, cfg)
	p, err := peer.PreviewDelete(ctx, []string{s.ID})
	if err != nil || len(p.Items) != 1 || p.Items[0].Eligible || p.Items[0].CanDiscard || p.Items[0].Reason != "unknown-outcome" {
		t.Fatal(p, err)
	}
	if result, err := peer.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, []string{s.ID}); err != nil || len(result.Deleted) != 0 {
		t.Fatal(result, err)
	}
	if err = peer.Close(); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}

	e = mustOpen(t, cfg)
	view, err := e.Sessions().Get(ctx, s.ID)
	if err != nil || view.HistoryOnly {
		t.Fatal(view, err)
	}
	history, only, err := view.DisplayHistory(ctx)
	if err != nil || only || len(history) != 4 {
		t.Fatal(len(history), only, err)
	}
	latest, err := e.LatestRuns(ctx)
	if err != nil || latest[s.ID].ID != next.RunID || latest[s.ID].State != "Succeeded" || calls.Load() != 2 {
		t.Fatal(latest, err, calls.Load())
	}
	if _, err = e.ActiveRun(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("stale occupancy", err)
	}
	if _, err = e.Sessions().Delete(ctx, s.ID, Expect(view.Version)); !errors.Is(err, core.ErrBusy) {
		t.Fatal("discard without acknowledgement", err)
	}
	preview := func() DeletePreview {
		t.Helper()
		p, err := e.PreviewDelete(ctx, []string{s.ID})
		if err != nil || len(p.Items) != 1 || p.Items[0].Eligible || !p.Items[0].CanDiscard || p.Items[0].Reason != "unknown-outcome" {
			t.Fatal(p, err)
		}
		return p
	}
	p = preview()
	if result, err := e.ConfirmDelete(ctx, p.Token, []string{s.ID}); err != nil || len(result.Deleted) != 0 {
		t.Fatal(result, err)
	}
	if _, err = e.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, []string{s.ID}); !errors.Is(err, core.ErrDenied) {
		t.Fatal("upgraded replay", err)
	}
	p = preview()
	setJob := func(state, owner string) {
		t.Helper()
		if err := e.update(ctx, func(tx Transaction) error {
			j, err := get[jobRow](tx, "jobs", "job")
			if err != nil {
				return err
			}
			j.State, j.OwnerID = state, owner
			return put(tx, "jobs", j.ID, j)
		}); err != nil {
			t.Fatal(err)
		}
	}
	setJob("Running", e.owner.ID)
	if res, err := e.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, []string{s.ID}); err != nil || len(res.Deleted) != 0 {
		t.Fatal("new work bypassed the preview", res, err)
	}
	setJob("Unknown", e.owner.ID)
	p, err = e.PreviewDelete(ctx, []string{s.ID})
	if err != nil || p.Items[0].CanDiscard {
		t.Fatal("live process with unknown exit", p, err)
	}
	setJob("Unknown", strings.Repeat("a", 32))
	p = preview()
	for range 2 {
		result, err := e.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, []string{s.ID})
		if err != nil || len(result.Deleted) != 1 {
			t.Fatal(result, err)
		}
	}
	if _, err = e.Sessions().Get(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("replayed a worker")
	}
}

func TestHistoryOnlyIdleSessionDeletable(t *testing.T) {
	ctx := t.Context()
	cfg := Config{Root: t.TempDir(), DataDir: t.TempDir(), Toolset: toolset.Only("read_file"), Model: answerModel("saved")}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "test"})
	if _, err := s.Chat(ctx, "hi"); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Toolset = toolset.None()
	e = mustOpen(t, cfg)
	view, err := e.Sessions().Get(ctx, s.ID)
	if err != nil || !view.HistoryOnly {
		t.Fatal(view, err)
	}
	p, err := e.PreviewDelete(ctx, []string{s.ID})
	if err != nil || !p.Items[0].Eligible || p.Items[0].CanDiscard {
		t.Fatal(p, err)
	}
	if res, err := e.ConfirmDelete(ctx, p.Token, []string{s.ID}); err != nil || len(res.Deleted) != 1 {
		t.Fatal(res, err)
	}
}
