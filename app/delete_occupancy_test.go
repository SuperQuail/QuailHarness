package app

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestDeleteBeforeFirstDispatch(t *testing.T) {
	for _, scenario := range []string{"live", "reopened", "history-only"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := integrationContext(t)
			estimating := make(chan struct{}, 1)
			var generated atomic.Int32
			var owner *Engine
			model := costTestModel{
				estimate: func(ctx context.Context, _ core.Request) (core.Usage, error) {
					select {
					case estimating <- struct{}{}:
					case <-ctx.Done():
					}
					<-ctx.Done()
					if scenario != "live" {
						<-owner.ctx.Done()
					}
					return core.Usage{}, ctx.Err()
				},
				ModelFunc: func(context.Context, core.Request) (core.Reply, error) {
					generated.Add(1)
					return core.Reply{}, core.ErrDenied
				},
			}
			cfg := Config{DataDir: t.TempDir(), Root: t.TempDir(), Toolset: toolset.Only("read_file"), Model: model}
			owner = mustOpen(t, cfg)
			s := mustCreate(t, owner, SessionConfig{Budget: Budget{Tokens: 10000}})
			run, err := s.Send(ctx, "stop before dispatch")
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-estimating:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			e := owner
			if scenario != "live" {
				if _, err := owner.Runs().Cancel(ctx, run.ID, "stop", Expect(run.Version)); err != nil {
					t.Fatal(err)
				}
				if err := owner.Close(); err != nil {
					t.Fatal(err)
				}
				if scenario == "history-only" {
					cfg.Toolset = toolset.None()
				}
				e = mustOpen(t, cfg)
				if scenario == "reopened" {
					if got, err := e.Runs().Wait(ctx, run.ID); err != nil || got.State != "Cancelled" {
						t.Fatal(got, err)
					}
				}
			}
			ids := []string{s.ID}
			p, err := e.PreviewDelete(ctx, ids)
			if err != nil || len(p.Items) != 1 {
				t.Fatal(p, err)
			}
			item := p.Items[0]
			if item.Running != (scenario == "live") || item.Eligible != (scenario == "reopened") ||
				item.CanStop != (scenario == "live") || item.CanDiscard != (scenario == "history-only") {
				t.Fatal(p)
			}
			result, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, item.CanDiscard)
			checkDeleted(t, e, result, err, s.ID)
			if generated.Load() != 0 || len(estimating) != 0 {
				t.Fatal("started work to delete a session", generated.Load())
			}
		})
	}
}

// Hold the dispatched request beyond the stop signal until the process exits.
// The next owner sees a durable cancellation request without a final receipt.
func openLostStopOwner(t *testing.T, cfg *Config, calls agentTestModel) (*Engine, *atomic.Int32) {
	t.Helper()
	var owner *Engine
	var generated atomic.Int32
	cfg.Model = core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		generated.Add(1)
		reply, err := calls.generate(ctx, req)
		if ctx.Err() != nil {
			<-owner.ctx.Done()
		}
		return reply, err
	})
	owner = mustOpen(t, *cfg)
	return owner, &generated
}

func TestDeleteUnconfirmedStopDepartedOwner(t *testing.T) {
	for _, scenario := range []string{"history-only", "peer", "reclaimed"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			cfg := Config{DataDir: t.TempDir(), Root: t.TempDir(), Toolset: toolset.Only("read_file")}
			owner, generated := openLostStopOwner(t, &cfg, calls)
			s, run, call := blockedRun(t, ctx, owner, calls, "pending stop")
			ids := []string{s.ID}
			if _, err := owner.Runs().Cancel(ctx, run.ID, "stop", Expect(run.Version)); err != nil {
				t.Fatal(err)
			}
			live := stopPreview(t, owner, s.ID, "cancel-unconfirmed")
			if live.Items[0].Running || !errors.Is(call.ctx.Err(), context.Canceled) {
				t.Fatal("stop was not requested", live)
			}
			var peer *Engine
			if scenario == "peer" {
				peer = mustOpen(t, cfg)
			}
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
			if peer == nil {
				old := cfg
				old.Toolset = toolset.None()
				peer = mustOpen(t, old)
				view, err := peer.Sessions().Get(ctx, s.ID)
				if err != nil || !view.HistoryOnly || !peer.blockedSessions[s.ID] {
					t.Fatal("expected incompatible frozen tools", view, err)
				}
			}
			if _, err := peer.Sessions().Delete(ctx, s.ID, Expect(s.Version)); !errors.Is(err, core.ErrBusy) {
				t.Fatal("single deletion bypassed occupancy", err)
			}
			p, err := peer.PreviewDelete(ctx, ids)
			if err != nil || len(p.Items) != 1 || p.Items[0].Reason != "cancel-unconfirmed" || p.Items[0].Running || p.Items[0].Eligible || !p.Items[0].CanDiscard || p.Items[0].CanStop {
				t.Fatal("no worker remains to acknowledge cancellation", p, err)
			}
			if scenario == "reclaimed" {
				newOwner := mustOpen(t, cfg)
				if got, err := newOwner.Runs().Wait(ctx, run.ID); err != nil || got.State != "Cancelled" {
					t.Fatal(got, err)
				}
				result, err := peer.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, ids)
				if err != nil || result.Skipped[s.ID] != "changed" || len(result.Deleted) != 0 {
					t.Fatal("deleted after ownership changed", result, err)
				}
				if current, err := newOwner.Runs().Status(ctx, run.ID); err != nil || current.State != "Cancelled" {
					t.Fatal(current, err)
				}
			} else {
				for range 2 {
					result, err := peer.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, ids)
					checkDeleted(t, peer, result, err, s.ID)
				}
				if err := peer.Close(); err != nil {
					t.Fatal(err)
				}
				reopened := mustOpen(t, cfg)
				if _, err := reopened.Runs().Status(ctx, run.ID); !errors.Is(err, core.ErrNotFound) {
					t.Fatal("reopened deleted run", err)
				}
			}
			if generated.Load() != 1 {
				t.Fatal("reran model", generated.Load())
			}
		})
	}
}

func TestDeleteUnconfirmedStopProtectsUnverifiedWork(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Root: t.TempDir(), Toolset: toolset.Of(toolset.Delegation)}
	e, _ := openLostStopOwner(t, &cfg, calls)
	s, run, _ := blockedRun(t, ctx, e, calls, "lost dispatch")
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "review", ReturnForm: "report"})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true).answer <- core.Reply{Text: "conclusion without evidence"}
	if results, err := e.Agents().WaitAll(ctx, []string{child.ID}); err != nil || results[0].State != "Partial" {
		t.Fatal(results, err)
	}
	if _, err := e.Runs().Cancel(ctx, run.ID, "stop before owner exits", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	owner := e.owner.ID
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Toolset = toolset.None()
	e = mustOpen(t, cfg)
	ids := []string{s.ID}
	frame, err := read[executionFrame](ctx, e, "frames", run.TaskID)
	if err != nil || !frame.InFlight || frame.Dispatch == nil {
		t.Fatal("expected interrupted dispatch", err)
	}
	task, err := read[taskRow](ctx, e, "tasks", run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	partial, foreign := frame, task
	partial.Dispatch = nil
	foreign.Scope += "-foreign"
	instance, err := read[childRow](ctx, e, "instances", child.ID)
	if err != nil {
		t.Fatal(err)
	}
	active, wrongParent, wrongResult := instance, instance, instance
	active.State = "Running"
	wrongParent.ParentID = "other"
	wrongResult.Result.State = "Succeeded"
	childTask, err := read[taskRow](ctx, e, "tasks", child.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	missingDescendant := childTask
	missingDescendant.Children = []string{"missing"}
	tool := callRow{TaskID: run.TaskID, RunID: run.ID, Effect: true, EffectState: "Dispatched", Result: core.ToolResult{CallID: "dispatched", State: "Running"}}
	p, err := e.PreviewDelete(ctx, ids)
	if err != nil || !p.Items[0].CanDiscard {
		t.Fatal(p, err)
	}
	if result, err := e.ConfirmDelete(ctx, p.Token, ids); err != nil || result.Skipped[s.ID] != "cancel-unconfirmed" {
		t.Fatal("ordinary confirmation", result, err)
	}
	for _, tc := range []struct {
		name, bucket, key string
		before, after     any
	}{
		{"missing-owner", "run_owners", run.ID, owner, nil},
		{"live-owner", "run_owners", run.ID, owner, e.owner.ID},
		{"partial-marker", "frames", task.ID, frame, partial},
		{"tool-dispatched", "tool_calls", tool.Result.CallID, nil, tool},
		{"wrong-scope", "tasks", task.ID, task, foreign},
		{"missing-child", "instances", child.ID, instance, nil},
		{"missing-child-task", "tasks", child.TaskID, childTask, nil},
		{"missing-descendant", "tasks", child.TaskID, childTask, missingDescendant},
		{"active-child", "instances", child.ID, instance, active},
		{"wrong-parent", "instances", child.ID, instance, wrongParent},
		{"wrong-result", "instances", child.ID, instance, wrongResult},
		{"child-frame", "frames", child.TaskID, nil, frame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := e.PreviewDelete(ctx, ids)
			if err != nil || !p.Items[0].CanDiscard {
				t.Fatal(p, err)
			}
			set := func(value any) {
				t.Helper()
				if err := e.update(ctx, func(tx Transaction) error {
					if value == nil {
						return tx.Delete(tc.bucket, tc.key)
					}
					return put(tx, tc.bucket, tc.key, value)
				}); err != nil {
					t.Fatal(err)
				}
			}
			set(tc.after)
			defer set(tc.before)
			current, err := e.PreviewDelete(ctx, ids)
			if err != nil || current.Items[0].CanStop || current.Items[0].CanDiscard || current.Items[0].Eligible {
				t.Fatal(current, err)
			}
			if result, err := e.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, ids); err != nil || result.Skipped[s.ID] != "changed" {
				t.Fatal("stale cleanup", result, err)
			}
		})
	}
	p, err = e.PreviewDelete(ctx, ids)
	if err != nil || !p.Items[0].CanDiscard {
		t.Fatal(p, err)
	}
	childTask.Version++
	if err := e.update(ctx, func(tx Transaction) error {
		return put(tx, "tasks", child.TaskID, childTask)
	}); err != nil {
		t.Fatal(err)
	}
	if result, err := e.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, ids); err != nil || result.Skipped[s.ID] != "changed" {
		t.Fatal("deleted after child version changed", result, err)
	}
	p, err = e.PreviewDelete(ctx, ids)
	if err != nil || p.Items[0].Running || p.Items[0].CanStop || !p.Items[0].CanDiscard {
		t.Fatal("finished child blocked deletion", p, err)
	}
	result, err := e.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, ids)
	checkDeleted(t, e, result, err, s.ID)
	if _, err := e.Agents().Result(ctx, child.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("child survived deletion", err)
	}
}

func TestDeleteRunningWithPriorUnknown(t *testing.T) {
	for _, scenario := range []string{"delete", "changed-during-stop"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate)}
			old := mustOpen(t, cfg)
			s, first, _ := blockedRun(t, ctx, old, calls, "lost reply")
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			// Losing a dispatch receipt and reopening creates a real terminal
			// Unknown. A subsequent turn on the same session is still allowed.
			var generated atomic.Int32
			release := make(chan struct{})
			defer close(release)
			cfg.Model = core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
				generated.Add(1)
				reply, err := calls.generate(ctx, req)
				<-release
				return reply, err
			})
			e := mustOpen(t, cfg)
			if res, err := e.Runs().Wait(ctx, first.ID); err != nil || res.State != "Unknown" || generated.Load() != 0 {
				t.Fatal("recovery", res, err, generated.Load())
			}
			ids := []string{s.ID}
			p, err := e.PreviewDelete(ctx, ids)
			if err != nil || p.Items[0].Running || p.Items[0].CanStop || !p.Items[0].CanDiscard {
				t.Fatal(p, err)
			}
			s, err = e.Sessions().Get(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Send(ctx, "new work")
			if err != nil {
				t.Fatal(err)
			}
			call := calls.next(t, ctx, false)
			if result, err := e.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, ids); err != nil || result.Skipped[s.ID] != "changed" {
				t.Fatal("discarded new run", result, err)
			}
			for _, mode := range []string{"ordinary", "discard", "stop", "both"} {
				p, err = e.PreviewDelete(ctx, ids)
				if err != nil || p.Items[0].Reason != "running" || p.Items[0].Eligible || !p.Items[0].Running || !p.Items[0].CanDiscard || !p.Items[0].CanStop {
					t.Fatal(p, err)
				}
				if mode == "both" {
					break
				}
				var result DeleteResult
				switch mode {
				case "ordinary":
					result, err = e.ConfirmDelete(ctx, p.Token, ids)
				case "discard":
					result, err = e.ConfirmDeleteIncludingUnconfirmed(ctx, p.Token, ids)
				case "stop":
					result, err = e.ConfirmDeleteStopping(ctx, p.Token, ids, false)
				}
				if err != nil || result.Skipped[s.ID] != "running" || call.ctx.Err() != nil {
					t.Fatal(mode, result, err)
				}
				if _, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, true); !errors.Is(err, core.ErrDenied) {
					t.Fatal("upgraded confirmation", err)
				}
			}
			out := make(chan stopResult, 1)
			go func() {
				result, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, true)
				out <- stopResult{result, err}
			}()
			select {
			case <-call.ctx.Done():
			case got := <-out:
				t.Fatal("did not wait for cancellation", got)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if scenario == "changed-during-stop" {
				if err := e.update(ctx, func(tx Transaction) error {
					r, err := get[runRow](tx, "runs", first.ID)
					if err != nil {
						return err
					}
					r.Version++
					return put(tx, "runs", r.ID, r)
				}); err != nil {
					t.Fatal(err)
				}
			}
			release <- struct{}{}
			got := <-out
			replay, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, true)
			for _, res := range []stopResult{got, {replay, err}} {
				if scenario == "delete" {
					checkDeleted(t, e, res.result, res.err, s.ID)
				} else if res.err != nil || res.result.Skipped[s.ID] != "changed" || len(res.result.Deleted) != 0 {
					t.Fatal("discarded a changed outcome", res)
				}
			}
			if generated.Load() != 1 {
				t.Fatal("reran model", generated.Load())
			}
		})
	}
}

func TestDeleteWaitingParentWithActiveChild(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.Questions)})
	s, run, parent := blockedRun(t, ctx, e, calls, "parent")
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "child"})
	if err != nil {
		t.Fatal(err)
	}
	worker := calls.next(t, ctx, true)
	parent.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("q", "ask_user", `{"question":"continue?"}`)}}
	if res, err := e.waitRun(ctx, run.ID, true); err != nil || res.WaitReason != "input" {
		t.Fatal(res, err)
	}
	p := stopPreview(t, e, s.ID, "pending-input")
	if !p.Items[0].Running || worker.ctx.Err() != nil {
		t.Fatal("waiting parent hid active child", p)
	}
	if _, err := e.Agents().Interrupt(ctx, child.ID, "stop this branch"); err != nil {
		t.Fatal(err)
	}
	if got, err := e.Agents().WaitAll(ctx, []string{child.ID}); err != nil || got[0].State != "Cancelled" {
		t.Fatal(got, err)
	}
	if stopPreview(t, e, s.ID, "pending-input").Items[0].Running {
		t.Fatal("finished child kept waiting parent active")
	}
	result, err := e.ConfirmDeleteStopping(ctx, p.Token, []string{s.ID}, false)
	if err != nil || result.Skipped[s.ID] != "changed" {
		t.Fatal("stale child state", result, err)
	}
}

func TestDeleteAnswerRace(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Questions)}
	owner, peer := mustOpen(t, cfg), mustOpen(t, cfg)
	s, run, call := blockedRun(t, ctx, owner, calls, "waiting")
	if !stopPreview(t, peer, s.ID, "running").Items[0].Running {
		t.Fatal("missing stop prompt")
	}
	call.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("q", "ask_user", `{"question":"continue?"}`)}}
	if res, err := owner.waitRun(ctx, run.ID, true); err != nil || res.WaitReason != "input" {
		t.Fatal(res, err)
	}
	p := stopPreview(t, peer, s.ID, "pending-input")
	if p.Items[0].Running {
		t.Fatal(p)
	}
	current, err := owner.ActiveRun(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Runs().Append(ctx, run.ID, "yes", Expect(current.Version)); err != nil {
		t.Fatal(err)
	}
	next := calls.next(t, ctx, false)
	result, err := peer.ConfirmDeleteStopping(ctx, p.Token, []string{s.ID}, false)
	if err != nil || result.Skipped[s.ID] != "changed" || next.ctx.Err() != nil {
		t.Fatal("cancelled new work", result, err)
	}
}
