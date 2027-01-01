package app

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestTodoHostPolicy(t *testing.T) {
	for _, verdict := range []string{"allow", "ask", "deny"} {
		t.Run(verdict, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			e := mustOpen(t, Config{Toolset: todoTools(), Mode: core.AutoApprove, Model: core.ModelFunc(calls.generate),
				Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
					return core.Decision{Verdict: verdict}, nil
				})})
			s := mustCreate(t, e, SessionConfig{Scope: "work"})
			r, err := s.Send(ctx, "control")
			if err != nil {
				t.Fatal(err)
			}
			calls.next(t, ctx, false)
			call := todoCall("todo_write", todoFirst)
			checkToolVerdict(t, e, r.TaskID, call, verdict)
			result, err := e.Tools().Call(ctx, r.TaskID, call, Key("policy"))
			if err != nil {
				t.Fatal(err)
			}
			if verdict == "ask" {
				if snap, err := s.RunSnapshot(ctx); err != nil || result.State != "Pending" || snap.TodoPlan != nil {
					t.Fatal(result, snap, err)
				}
				if _, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: result.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
					t.Fatal(err)
				}
				result, err = e.Tools().Result(ctx, result.CallID)
				if err != nil {
					t.Fatal(err)
				}
			}
			snap, err := s.RunSnapshot(ctx)
			if err != nil || verdict == "deny" && (result.State != "Denied" || snap.TodoPlan != nil) || verdict != "deny" && (result.State != "Succeeded" || snap.TodoPlan == nil || snap.TodoPlan.Version != 1) {
				t.Fatal(verdict, result, snap, err)
			}
			if reviews := bucketRows[ApprovalReview](t, e, "approval_reviews"); len(reviews) != 0 {
				t.Fatal(reviews)
			}
		})
	}
}

func TestTodoFrozenSelection(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Toolset: toolset.Of(toolset.Discovery), Model: core.ModelFunc(calls.generate)}
	e := mustOpen(t, cfg)
	old := mustCreate(t, e, SessionConfig{Scope: "work"})
	before, err := read[sessionRow](ctx, e, "sessions", old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Toolset = cfg.Toolset.With(toolset.Todo)
	e = mustOpen(t, cfg)
	old, err = e.Sessions().Get(ctx, old.ID)
	if err != nil || old.HistoryOnly {
		t.Fatal(err)
	}
	r, err := old.Send(ctx, "frozen")
	if err != nil {
		t.Fatal(err)
	}
	assertTodoDenied(t, ctx, e, r.TaskID, calls.next(t, ctx, false).req)
	after, err := read[sessionRow](ctx, e, "sessions", old.ID)
	if err != nil || !slices.Equal(before.Main, after.Main) || !slices.Equal(before.Allowed, after.Allowed) {
		t.Fatal("a restart widened old grants", err)
	}
	fresh := mustCreate(t, e, SessionConfig{Scope: "work"})
	if _, err := fresh.Send(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	if req := calls.next(t, ctx, false).req; !slices.ContainsFunc(req.Tools, func(d core.ToolDef) bool { return d.Ref.Name == "todo_write" }) {
		t.Fatal("fresh session lost its own grants")
	}
}

func TestTodoPreservedAtTermination(t *testing.T) {
	for _, state := range []string{"Cancelled", "Failed", "Succeeded"} {
		t.Run(state, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			e := mustOpen(t, Config{DataDir: t.TempDir(), Toolset: todoTools(), Model: core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
				reply, err := calls.generate(ctx, req)
				if reply.Text == "fail" {
					return core.Reply{}, errors.New("offline failure")
				}
				return reply, err
			})})
			s := mustCreate(t, e, SessionConfig{Scope: "work"})
			r, err := s.Send(ctx, "check")
			if err != nil {
				t.Fatal(err)
			}
			turn := calls.next(t, ctx, false)
			v, err := e.Tools().Call(ctx, r.TaskID, todoCall("todo_write", todoFirst), Key("first"))
			if err != nil || v.State != "Succeeded" {
				t.Fatal(v, err)
			}
			before, err := s.RunSnapshot(ctx)
			if err != nil || before.TodoPlan == nil || before.TodoPlan.Items[0].Status != TodoInProgress {
				t.Fatal(before, err)
			}
			assertState := func(state string) {
				t.Helper()
				got, err := s.RunSnapshot(ctx)
				if err != nil || got.State != state || !reflect.DeepEqual(got.TodoPlan, before.TodoPlan) {
					t.Fatal("unexpected checklist", state, got, err)
				}
			}
			clear := todoCall("todo_write", `{"expected_version":1,"items":[]}`)
			assertState("Running")
			switch state {
			case "Cancelled":
				if _, err := e.Runs().Cancel(ctx, r.ID, "stop", Expect(before.Version)); err != nil {
					t.Fatal(err)
				}
			case "Failed":
				turn.answer <- core.Reply{Text: "fail"}
			default:
				turn.answer <- core.Reply{Text: "ok"}
			}
			done, err := e.Runs().Wait(ctx, r.ID)
			if err != nil || done.State != state {
				t.Fatal(done, err)
			}
			if _, err := e.Tools().Call(ctx, r.TaskID, clear); !errors.Is(err, core.ErrDenied) {
				t.Fatal("late write", err)
			}
			assertState(state)
			ids := []string{s.ID}
			preview, err := e.PreviewDelete(ctx, ids)
			if err != nil {
				t.Fatal(err)
			}
			removed, err := e.ConfirmDelete(ctx, preview.Token, ids)
			if err != nil || len(removed.Deleted) != 1 {
				t.Fatal(removed, err)
			}
			assertTodoDeleted(t, ctx, e, r)
			if _, err := read[operation](ctx, e, "requests", "first"); !errors.Is(err, core.ErrNotFound) {
				t.Fatal("batch delete retained request", err)
			}
			if _, err := e.Tools().Result(ctx, v.CallID); !errors.Is(err, core.ErrNotFound) {
				t.Fatal("batch delete retained receipt", err)
			}
		})
	}
}

type todoFaultStore struct{ Store }
type todoFaultTx struct{ Transaction }

func (s todoFaultStore) Update(ctx context.Context, f func(Transaction) error) error {
	if ctx.Value(todoFaultStore{}) != nil {
		return s.Store.Update(ctx, func(tx Transaction) error { return f(todoFaultTx{tx}) })
	}
	return s.Store.Update(ctx, f)
}

func (tx todoFaultTx) Put(bucket, key string, value []byte) error {
	if bucket == "requests" && key == "atomic" {
		return core.ErrBusy
	}
	return tx.Transaction.Put(bucket, key, value)
}

type todoProbeRunner struct{ calls atomic.Int32 }

func (r *todoProbeRunner) Run(context.Context, core.ToolContext) (json.RawMessage, error) {
	r.calls.Add(1)
	return nil, core.ErrDenied
}
func (r *todoProbeRunner) CaptureCheckpoint(context.Context, core.WorkspaceRef) (local.Snapshot, error) {
	r.calls.Add(1)
	return local.Snapshot{}, core.ErrDenied
}

func TestTodoAtomicAndConcurrent(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	runner := &todoProbeRunner{}
	e := mustOpen(t, Config{Store: todoFaultStore{NewMemoryStore()}, Root: t.TempDir(), Runner: runner, Toolset: todoTools(), Model: core.ModelFunc(calls.generate)})
	s := mustCreate(t, e, SessionConfig{Scope: "work"})
	r, err := s.Send(ctx, "plan")
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, false)
	before, err := s.RunSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	call := todoCall("todo_write", todoFirst)
	fault := context.WithValue(ctx, todoFaultStore{}, true)
	if _, err := e.Tools().Call(fault, r.TaskID, call, Key("atomic")); !errors.Is(err, core.ErrBusy) {
		t.Fatal("missing injected rollback", err)
	}
	if got, err := s.RunSnapshot(ctx); err != nil || got.Cursor != before.Cursor || got.TodoPlan != nil {
		t.Fatal("partial write", got, err)
	}
	if rows, err := list[callRow](ctx, e, "tool_calls"); err != nil || len(rows) != 0 {
		t.Fatal("partial receipt", rows, err)
	}
	type result struct {
		core.ToolResult
		err error
	}
	results := make(chan result, 2)
	for _, key := range []string{"atomic", "other"} {
		go func() {
			v, err := e.Tools().Call(ctx, r.TaskID, call, Key(key))
			results <- result{v, err}
		}()
	}
	counts := map[string]int{}
	for range 2 {
		v := <-results
		if v.err != nil || v.State == "Failed" && (v.Failure == nil || v.Failure.Code != "conflict") {
			t.Fatal(v)
		}
		counts[v.State]++
	}
	got, err := s.RunSnapshot(ctx)
	if err != nil || got.Cursor != before.Cursor+1 || got.Version != before.Version || got.TodoPlan == nil || got.TodoPlan.Version != 1 || counts["Succeeded"] != 1 || counts["Failed"] != 1 {
		t.Fatal("writes were not serialized", counts, got, err)
	}
	if only, err := e.RunUpdatesOnly(ctx, r.ID, before.Cursor, got.Cursor); err != nil || !only || runner.calls.Load() != 0 {
		t.Fatal("extra tool or runner activity", only, runner.calls.Load(), err)
	}
}
