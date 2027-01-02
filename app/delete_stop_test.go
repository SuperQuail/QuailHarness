package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func stopPreview(t *testing.T, e *Engine, id, reason string, others ...string) DeletePreview {
	t.Helper()
	p, err := e.PreviewDelete(t.Context(), append([]string{id}, others...))
	if err != nil || len(p.Items) == 0 || p.Items[0].ID != id || p.Items[0].Reason != reason || !p.Items[0].CanStop || p.Items[0].CanDiscard || p.Items[0].Eligible {
		t.Fatalf("stop preview: %+v %v", p, err)
	}
	return p
}

func checkDeleted(t *testing.T, e *Engine, result DeleteResult, err error, ids ...string) {
	t.Helper()
	if err != nil || !slices.Equal(result.Deleted, ids) || len(result.Skipped) != 0 {
		t.Fatalf("deletion: %+v %v, want %v", result, err, ids)
	}
	for _, id := range ids {
		if _, err := e.Sessions().Get(t.Context(), id); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("session %q survived: %v", id, err)
		}
	}
}

type stopResult struct {
	result DeleteResult
	err    error
}

func confirmStopAsync(ctx context.Context, e *Engine, token string, ids ...string) <-chan stopResult {
	out := make(chan stopResult, 1)
	go func() {
		result, err := e.ConfirmDeleteStopping(ctx, token, ids, false)
		out <- stopResult{result, err}
	}()
	return out
}

func TestConfirmDeleteStoppingRequiresConsent(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate)})
	s, run, call := blockedRun(t, ctx, e, calls, "work")
	idle := mustCreate(t, e, SessionConfig{Scope: "another"})
	ids := []string{s.ID, idle.ID}
	for _, confirm := range []func(context.Context, string, []string) (DeleteResult, error){e.ConfirmDelete, e.ConfirmDeleteIncludingUnconfirmed} {
		p := stopPreview(t, e, s.ID, "running")
		result, err := confirm(ctx, p.Token, ids[:1])
		if err != nil || result.Skipped[s.ID] != "running" || len(result.Deleted) != 0 {
			t.Fatal(result, err)
		}
		if _, err := e.ConfirmDeleteStopping(ctx, p.Token, ids[:1], false); !errors.Is(err, core.ErrDenied) {
			t.Fatal("upgraded a previous decision", err)
		}
	}
	stale := stopPreview(t, e, s.ID, "running")
	expirePreview(t, ctx, e, stale.Token)
	if _, err := e.ConfirmDeleteStopping(ctx, stale.Token, ids[:1], false); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("expired", err)
	}
	p := stopPreview(t, e, s.ID, "running", idle.ID)
	if !p.Items[0].Running || p.Items[1].Running {
		t.Fatal("unexpected stop prompt", p)
	}
	before := storeDigest(t, e)
	if _, err := e.ConfirmDeleteStopping(ctx, p.Token, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ConfirmDeleteStopping(ctx, p.Token, []string{s.ID, "outside"}, false); !errors.Is(err, core.ErrDenied) {
		t.Fatal("expanded preview", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.ConfirmDeleteStopping(cancelled, p.Token, ids, false); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if before != storeDigest(t, e) || call.ctx.Err() != nil {
		t.Fatal("work or storage changed before confirmation")
	}
	result, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, false)
	checkDeleted(t, e, result, err, ids...)
	if !errors.Is(call.ctx.Err(), context.Canceled) {
		t.Fatal("model was still executing")
	}
	for _, bucket := range []string{"runs", "tasks", "frames", "leases", "attempts", "events:" + run.ID} {
		if values := bucketRows[json.RawMessage](t, e, bucket); len(values) != 0 {
			t.Fatalf("retained %s: %d", bucket, len(values))
		}
	}
	mustCreate(t, e, SessionConfig{ID: s.ID})
	before = storeDigest(t, e)
	result, err = e.ConfirmDeleteStopping(ctx, p.Token, []string{idle.ID, s.ID}, false)
	if err != nil || !slices.Equal(result.Deleted, ids) || before != storeDigest(t, e) {
		t.Fatal("replay", result, err)
	}
	if _, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, true); !errors.Is(err, core.ErrDenied) {
		t.Fatal("upgraded discard", err)
	}
}

func TestConfirmDeleteStoppingWaitsAndRetriesAfterCallerCancellation(t *testing.T) {
	ctx := integrationContext(t)
	started, stopping, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	e := mustOpen(t, Config{Model: core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		close(started)
		<-ctx.Done()
		close(stopping)
		<-release
		return core.Reply{}, ctx.Err()
	})})
	defer close(release)
	s := mustCreate(t, e, SessionConfig{})
	run, err := s.Send(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	other := mustCreate(t, e, SessionConfig{})
	p := stopPreview(t, e, s.ID, "running", other.ID)
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	out := confirmStopAsync(request, e, p.Token, s.ID)
	select {
	case <-stopping:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got, err := e.ActiveRun(ctx, s.ID); err != nil || got.ID != run.ID || got.State != "CancelRequested" {
		t.Fatal("purged before terminal receipt", got, err)
	}
	if current, err := read[runRow](ctx, e, "runs", run.ID); err != nil || current.UserStopped {
		t.Fatal("deletion was recorded as an explicit conversation stop", err)
	}
	if stopPreview(t, e, s.ID, "cancel-unconfirmed").Items[0].Running {
		t.Fatal("cancellation already requested")
	}
	if _, err := e.ConfirmDeleteStopping(ctx, p.Token, []string{s.ID, other.ID}, false); !errors.Is(err, core.ErrDenied) {
		t.Fatal("widened during stop", err)
	}
	cancel()
	if got := <-out; !errors.Is(got.err, context.Canceled) || len(got.result.Deleted) != 0 {
		t.Fatal(got)
	}
	if _, err := e.Sessions().Get(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	retry := confirmStopAsync(ctx, e, p.Token, s.ID)
	release <- struct{}{}
	got := <-retry
	checkDeleted(t, e, got.result, got.err, s.ID)
	if _, err := e.Sessions().Get(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteInterruptedConfirmationCannotGrantChildFollowup(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	release := make(chan struct{})
	defer close(release)
	e := mustOpen(t, Config{
		Toolset: toolset.Of(toolset.Delegation),
		Model: core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
			reply, err := calls.generate(ctx, req)
			if !isChildRequest(req) {
				<-release
			}
			return reply, err
		}),
	})
	s, run, parent := blockedRun(t, ctx, e, calls, "parent")
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "review"})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true)
	p := stopPreview(t, e, s.ID, "running")
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	out := confirmStopAsync(request, e, p.Token, s.ID)
	select {
	case <-parent.ctx.Done():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	if got := <-out; !errors.Is(got.err, context.Canceled) || len(got.result.Deleted) != 0 {
		t.Fatal(got)
	}
	release <- struct{}{}
	if done, err := e.Runs().Wait(ctx, run.ID); err != nil || done.State != "Cancelled" {
		t.Fatal(done, err)
	}
	if got, err := e.Agents().Result(ctx, child.ID); err != nil || got.State != "Cancelled" || got.Reason != "parent_stopped" {
		t.Fatal("deletion was recorded as a child conversation stop", got, err)
	}
	activity, err := s.SessionActivity(ctx, []string{run.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range activity {
		if row.Agent != nil && row.TaskID == child.TaskID {
			if row.Agent.CanContinue {
				t.Fatal("deletion granted a new child conversation")
			}
			return
		}
	}
	t.Fatal("child activity missing after cancellation")
}

func TestConfirmDeleteStoppingBindsRunAndIncarnation(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate)})
	s, run, call := blockedRun(t, ctx, e, calls, "old")
	ids := []string{s.ID}
	p := stopPreview(t, e, s.ID, "running")
	if _, err := e.Runs().Append(ctx, run.ID, "new instruction", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	// Appending may already have interrupted the superseded request.
	// A stale deletion must leave the request for the new instruction alive.
	call.answer <- core.Reply{Text: "superseded"}
	updated := calls.next(t, ctx, false)
	result, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, false)
	if err != nil || result.Skipped[s.ID] != "changed" || updated.ctx.Err() != nil {
		t.Fatal("stale control version", result, err)
	}
	p = stopPreview(t, e, s.ID, "running")
	updated.answer <- core.Reply{Text: "finished"}
	if _, err := e.Runs().Wait(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	fresh := mustCreate(t, e, SessionConfig{ID: s.ID})
	next, err := fresh.Send(ctx, "new")
	if err != nil || fresh.Version != p.Items[0].Version {
		t.Fatal(err, fresh.Version)
	}
	current := calls.next(t, ctx, false)
	result, err = e.ConfirmDeleteStopping(ctx, p.Token, ids, false)
	if err != nil || result.Skipped[s.ID] != "recreated" || current.ctx.Err() != nil {
		t.Fatal("recreated", result, err)
	}
	p = stopPreview(t, e, fresh.ID, "running")
	current.answer <- core.Reply{Text: "done"}
	if _, err := e.Runs().Wait(ctx, next.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Send(ctx, "next"); err != nil {
		t.Fatal(err)
	}
	current = calls.next(t, ctx, false)
	result, err = e.ConfirmDeleteStopping(ctx, p.Token, ids, false)
	if err != nil || result.Skipped[s.ID] != "changed" || current.ctx.Err() != nil {
		t.Fatal("new turn", result, err)
	}
}

func TestConfirmDeleteStoppingBindsChildAndWaitsForPeer(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation)}
	e, peer := mustOpen(t, cfg), mustOpen(t, cfg)
	s, run, parent := blockedRun(t, ctx, e, calls, "parent")
	p := stopPreview(t, peer, s.ID, "running")
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "child"})
	if err != nil {
		t.Fatal(err)
	}
	worker := calls.next(t, ctx, true)
	result, err := peer.ConfirmDeleteStopping(ctx, p.Token, []string{s.ID}, false)
	if err != nil || result.Skipped[s.ID] != "changed" || parent.ctx.Err() != nil || worker.ctx.Err() != nil {
		t.Fatal("new child", result, err)
	}
	p = stopPreview(t, peer, s.ID, "running")
	result, err = peer.ConfirmDeleteStopping(ctx, p.Token, []string{s.ID}, false)
	checkDeleted(t, e, result, err, s.ID)
	if worker.ctx.Err() == nil || parent.ctx.Err() == nil {
		t.Fatal("active worker survived deletion")
	}
	if _, err := e.Agents().Result(ctx, child.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestConfirmDeleteStoppingBackgroundJob(t *testing.T) {
	for _, scenario := range []string{"terminal", "replacement", "new-turn", "denied", "unknown", "wrong-owner", "waiting-job"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			stopped := make(chan struct{}, 1)
			var stops atomic.Int32
			var e *Engine
			var sessionID string
			runner := watchedStub{done: make(chan json.RawMessage, 1), RunnerFunc: func(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
				switch tc.Call.Tool.Name {
				case "exec_command":
					return raw(map[string]string{"job_id": "build", "process_ref": "private-generation", "state": "Running"}), nil
				case "job_stop":
					stops.Add(1)
					// Re-enter the store to catch a runner invoked under a writer lock.
					args, _ := decodeObject(tc.Call.Args)
					if _, err := e.Sessions().Get(ctx, sessionID); err != nil || args["job_id"] != "build" || args["process_ref"] != "private-generation" || args["reason"] == "" {
						t.Errorf("wrong owner or generation: %v %v", args, err)
					}
					if scenario == "denied" {
						return nil, core.ErrDenied
					}
					stopped <- struct{}{}
					return raw(jobReply{ID: "build", Process: "private-generation", State: "StopRequested"}), nil
				default:
					return nil, core.ErrUnsupported
				}
			}}
			e = mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands, toolset.Jobs, toolset.Questions)})
			s, run, model := blockedRun(t, ctx, e, calls, "job")
			sessionID = s.ID
			launch, err := e.Tools().Call(ctx, run.TaskID, resourceCall("exec_command", map[string]any{"argv": []string{"build"}, "background": true}))
			if err != nil || launch.State != "Succeeded" {
				t.Fatal(launch, err)
			}
			if scenario == "waiting-job" {
				model.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("q", "ask_user", `{"question":"wait?"}`)}}
				if got, err := e.waitRun(ctx, run.ID, true); err != nil || got.WaitReason != "input" {
					t.Fatal(got, err)
				}
				setState := func(state string) {
					t.Helper()
					if err := e.update(ctx, func(tx Transaction) error {
						job, err := get[jobRow](tx, "jobs", "build")
						if err != nil {
							return err
						}
						job.State = state
						return put(tx, "jobs", job.ID, job)
					}); err != nil {
						t.Fatal(err)
					}
				}
				setState("StopRequested")
				p := stopPreview(t, e, s.ID, "pending-input")
				if p.Items[0].Running {
					t.Fatal("stop already requested", p)
				}
				setState("Running")
				if !stopPreview(t, e, s.ID, "pending-input").Items[0].Running {
					t.Fatal("waiting root hid running job")
				}
				result, err := e.ConfirmDeleteStopping(ctx, p.Token, []string{s.ID}, false)
				if err != nil || result.Skipped[s.ID] != "changed" || stops.Load() != 0 {
					t.Fatal("same generation started executing", result, err)
				}
				if current, err := e.ActiveRun(ctx, s.ID); err != nil || current.ID != run.ID || current.WaitReason != "input" {
					t.Fatal("stale confirmation stopped waiting parent", current, err)
				}
				setState("Unknown")
				p, err = e.PreviewDelete(ctx, []string{s.ID})
				if err != nil || p.Items[0].CanStop || p.Items[0].CanDiscard || p.Items[0].Running || p.Items[0].Eligible {
					t.Fatal("missing exit receipt with live owner", p, err)
				}
				return
			}
			model.answer <- core.Reply{Text: "launched"}
			if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
				t.Fatal(result, err)
			}
			p := stopPreview(t, e, s.ID, "background-job")
			if stops.Load() != 0 || !p.Items[0].Running {
				t.Fatal("preview of active job", p, stops.Load())
			}
			ids := []string{s.ID}
			if scenario == "replacement" || scenario == "unknown" || scenario == "wrong-owner" {
				if err := e.update(ctx, func(tx Transaction) error {
					j, err := get[jobRow](tx, "jobs", "build")
					if err != nil {
						return err
					}
					switch scenario {
					case "replacement":
						j.ProcessRef = "replacement"
					case "unknown":
						j.State = "Unknown"
					case "wrong-owner":
						j.OwnerID = uid()
					}
					return put(tx, "jobs", j.ID, j)
				}); err != nil {
					t.Fatal(err)
				}
				result, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, true)
				if err != nil || result.Skipped[s.ID] != "changed" || stops.Load() != 0 {
					t.Fatal(result, err, stops.Load())
				}
				if scenario != "replacement" {
					p, err = e.PreviewDelete(ctx, ids)
					if err != nil || p.Items[0].CanStop || p.Items[0].CanDiscard || p.Items[0].Reason != "background-job" {
						t.Fatal(p, err)
					}
				}
				return
			}
			if scenario == "denied" {
				for range 2 {
					result, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, false)
					if err != nil || result.Skipped[s.ID] != "background-job" || stops.Load() != 1 {
						t.Fatal(result, err, stops.Load())
					}
				}
				if j, err := read[jobRow](ctx, e, "jobs", "build"); err != nil || j.State != "Running" {
					t.Fatal("invented terminal receipt", j, err)
				}
				return
			}
			out := confirmStopAsync(ctx, e, p.Token, s.ID)
			select {
			case <-stopped:
			case got := <-out:
				t.Fatal("deleted before stop", got)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if _, err := waitUntil(ctx, e, func() (jobRow, bool, error) {
				j, err := read[jobRow](ctx, e, "jobs", "build")
				return j, j.State == "StopRequested", err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Sessions().Get(ctx, s.ID); err != nil {
				t.Fatal("StopRequested was treated as terminal", err)
			}
			retry := confirmStopAsync(ctx, e, p.Token, s.ID)
			var next agentTestCall
			if scenario == "new-turn" {
				if _, err := s.Send(ctx, "replacement work"); err != nil {
					t.Fatal(err)
				}
				next = calls.next(t, ctx, false)
			}
			runner.done <- raw(jobReply{ID: "build", Process: "private-generation", State: "Stopped"})
			for _, got := range []stopResult{<-out, <-retry} {
				if scenario == "new-turn" {
					if got.err != nil || got.result.Skipped[s.ID] != "changed" || next.ctx.Err() != nil {
						t.Fatal(got)
					}
				} else {
					checkDeleted(t, e, got.result, got.err, s.ID)
					if _, err := read[jobRow](ctx, e, "jobs", "build"); !errors.Is(err, core.ErrNotFound) {
						t.Fatal("retained job", err)
					}
				}
			}
			if stops.Load() != 1 {
				t.Fatal("duplicate job_stop", stops.Load())
			}
		})
	}
}

func TestConfirmDeleteStoppingLateJobReceipt(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	started, release := make(chan struct{}), make(chan struct{})
	var stops atomic.Int32
	runner := core.RunnerFunc(func(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
		if tc.Call.Tool.Name != "exec_command" {
			stops.Add(1)
			return nil, core.ErrDenied
		}
		close(started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return raw(map[string]string{"job_id": "late", "process_ref": "new", "state": "Running"}), nil
		}
	})
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
	s, run, _ := blockedRun(t, ctx, e, calls, "late job")
	call := resourceCall("exec_command", map[string]any{"argv": []string{"build"}, "background": true})
	returned := make(chan error, 1)
	go func() {
		_, err := e.Tools().Call(ctx, run.TaskID, call)
		returned <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	p := stopPreview(t, e, s.ID, "running")
	out := confirmStopAsync(ctx, e, p.Token, s.ID)
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Cancelled" {
		t.Fatal(result, err)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(s.Version)); !errors.Is(err, core.ErrBusy) {
		t.Fatal("deleted under an executing tool", err)
	}
	close(release)
	if err := <-returned; err != nil {
		t.Fatal(err)
	}
	got := <-out
	if got.err != nil || got.result.Skipped[s.ID] != "changed" || stops.Load() != 0 {
		t.Fatal("late job was not in the preview", got, stops.Load())
	}
	stopPreview(t, e, s.ID, "background-job")
}

func TestConfirmDeleteStoppingSeparateDiscard(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate)})
	s, run, call := blockedRun(t, ctx, e, calls, "unknown")
	call.answer <- core.Reply{Text: "finished"}
	if _, err := e.Runs().Wait(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", run.ID)
		if err != nil {
			return err
		}
		task, err := get[taskRow](tx, "tasks", run.TaskID)
		if err != nil {
			return err
		}
		r.State, task.State = "Unknown", "Unknown"
		if err := put(tx, "runs", r.ID, r); err != nil {
			return err
		}
		return put(tx, "tasks", task.ID, task)
	}); err != nil {
		t.Fatal(err)
	}
	for _, discard := range []bool{false, true} {
		active, _, _ := blockedRun(t, ctx, e, calls, "active")
		p := stopPreview(t, e, active.ID, "running", s.ID)
		if !p.Items[1].CanDiscard || p.Items[1].CanStop {
			t.Fatal(p)
		}
		ids := []string{active.ID, s.ID}
		result, err := e.ConfirmDeleteStopping(ctx, p.Token, ids, discard)
		if discard {
			checkDeleted(t, e, result, err, ids...)
		} else if err != nil || !slices.Equal(result.Deleted, ids[:1]) || result.Skipped[s.ID] != "unknown-outcome" {
			t.Fatal(result, err)
		}
	}
}

func TestConfirmDeleteStoppingPendingDecisions(t *testing.T) {
	for _, reason := range []string{"pending-input", "pending-approval"} {
		t.Run(reason, func(t *testing.T) {
			ctx := integrationContext(t)
			reg := core.NewToolRegistry()
			var executions atomic.Int32
			if err := reg.Register(core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Read a record", Schema: json.RawMessage(`{"type":"object"}`)}, func(context.Context, json.RawMessage) (json.RawMessage, error) {
				executions.Add(1)
				return raw("record"), nil
			}); err != nil {
				t.Fatal(err)
			}
			policy := core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
				if tc.Call.Tool.Name == "lookup" {
					return core.Decision{Verdict: "ask"}, nil
				}
				return core.Decision{Verdict: "allow"}, nil
			})
			model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
				call := callForTest("q", "ask_user", `{"question":"wait?"}`)
				if reason == "pending-approval" {
					call = callForTest("read", "lookup", "{}")
				}
				return core.Reply{Calls: []core.ProposedCall{call}}, nil
			})
			e := mustOpen(t, Config{Model: model, Tools: reg, Policy: policy, Toolset: toolset.Of(toolset.Questions)})
			s := mustCreate(t, e, SessionConfig{})
			if _, err := s.Chat(ctx, "wait"); err != nil {
				t.Fatal(err)
			}
			p := stopPreview(t, e, s.ID, reason)
			if p.Items[0].Running {
				t.Fatal("waiting for a decision", p)
			}
			result, err := e.ConfirmDeleteStopping(ctx, p.Token, []string{s.ID}, false)
			checkDeleted(t, e, result, err, s.ID)
			if executions.Load() != 0 || len(bucketRows[callRow](t, e, "tool_calls")) != 0 || len(bucketRows[approvalRow](t, e, "approvals")) != 0 {
				t.Fatal("pending work executed or survived cancellation")
			}
		})
	}
}
