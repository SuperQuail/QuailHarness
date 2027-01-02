package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// A user can change direction while the first operation of a batch is running.
// Keep the first result and skip the rest of the batch on correction.
func TestInstructionBetweenTools(t *testing.T) {
	for _, action := range []string{"append", "unchanged"} {
		t.Run(action, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			tools := core.NewToolRegistry()
			started := make(chan struct{})
			release := make(chan struct{})
			var reads, writes atomic.Int32
			register := func(name string, handler core.Handler) {
				t.Helper()
				def := core.ToolDef{Ref: core.ToolRef{Name: name, Version: "1"}, Description: name, Schema: raw(map[string]string{"type": "object"})}
				if err := tools.Register(def, handler); err != nil {
					t.Fatal(err)
				}
			}
			register("lookup", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
				reads.Add(1)
				close(started)
				select {
				case <-release:
					return raw("contents"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			register("replace", func(context.Context, json.RawMessage) (json.RawMessage, error) {
				writes.Add(1)
				return raw("written"), nil
			})
			e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Tools: tools, DataDir: t.TempDir()})
			run, first := startAgentRun(t, ctx, e, calls)
			first.answer <- core.Reply{ReasoningSummary: "prior", Calls: []core.ProposedCall{callForTest("read", "lookup", "{}"), callForTest("write", "replace", "{}")}}
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			version := run.Version
			if action == "append" {
				for range 2 {
					rec, err := e.Runs().Append(ctx, run.ID, "only analyze", Expect(version), Key("correct"))
					if err != nil || rec.State != "Running" || rec.Version != version+1 {
						t.Fatal(rec, err)
					}
				}
			}
			close(release)
			next := calls.next(t, ctx, false)
			m := next.req.Messages
			if reads.Load() != 1 || len(m) < 4 || m[2].Parts[0].CallID != "read" || m[2].Parts[0].Failed || m[2].Text != `"contents"` || m[3].Parts[0].CallID != "write" {
				t.Fatalf("receipts = %+v", m)
			}
			if action == "unchanged" {
				if writes.Load() != 1 || len(m) != 4 || m[3].Parts[0].Failed {
					t.Fatalf("unchanged batch = %+v", m)
				}
			} else if writes.Load() != 0 || !m[3].Parts[0].Failed || !strings.Contains(m[3].Text, "Skipped") || len(m) != 5 || m[4].Text != "only analyze" {
				t.Fatalf("writes = %d, corrected request = %+v", writes.Load(), m)
			}
			next.answer <- core.Reply{Text: "done", ReasoningSummary: "latest"}
			if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
				t.Fatal(res, err)
			}
			session, err := e.Sessions().Get(ctx, run.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := session.SessionActivity(ctx, []string{run.ID})
			if err != nil {
				t.Fatal(err)
			}
			var summaries []string
			for _, a := range rows {
				if a.Kind == "summary" {
					summaries = append(summaries, a.Summary)
				}
			}
			want := "latest"
			if action == "unchanged" {
				want = "prior latest"
			}
			if strings.Join(summaries, " ") != want {
				t.Fatal("stale reasoning in history", summaries)
			}
		})
	}
}

func TestInstructionInterruptsModel(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, first := startAgentRun(t, ctx, e, calls)
	if _, err := e.Runs().Append(ctx, run.ID, "new request", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first.ctx.Done():
	case <-ctx.Done():
		t.Fatal("old generation still active")
	}
	next := calls.next(t, ctx, false)
	if last := next.req.Messages[len(next.req.Messages)-1]; last.Text != "new request" {
		t.Fatal(last)
	}
	next.answer <- core.Reply{Text: "corrected"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" || res.Text != "corrected" {
		t.Fatal(res, err)
	}
	trace, err := e.Events().Trace(ctx, run.ID, Page{})
	if err != nil {
		t.Fatal(err)
	}
	var original string
	var replaced int
	for _, event := range trace.Items {
		if event.Kind == "model.started" && original == "" {
			original = event.TurnID
		}
		if event.Kind == "model.superseded" {
			if event.TurnID != original || original == "" {
				t.Fatal("wrong preview superseded", event)
			}
			replaced++
		}
	}
	if replaced != 1 {
		t.Fatal("missing or duplicate supersession", replaced)
	}
}

func TestInstructionReopenKeepsEarlierReceipt(t *testing.T) {
	ctx := integrationContext(t)
	tools := core.NewToolRegistry()
	var reads, writes atomic.Int32
	for _, name := range []string{"lookup", "replace"} {
		def := core.ToolDef{Ref: core.ToolRef{Name: name, Version: "1"}, Description: name, Schema: raw(map[string]string{"type": "object"})}
		if err := tools.Register(def, func(context.Context, json.RawMessage) (json.RawMessage, error) {
			if name == "lookup" {
				reads.Add(1)
			} else {
				writes.Add(1)
			}
			return raw("saved result"), nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	policy := core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name == "replace" {
			return core.Decision{Verdict: "ask"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if len(req.Messages) == 1 {
			return core.Reply{Calls: []core.ProposedCall{callForTest("a", "lookup", "{}"), callForTest("b", "replace", "{}"), callForTest("c", "replace", "{}")}}, nil
		}
		m := req.Messages
		if len(m) != 6 || m[2].Text != `"saved result"` || m[2].Parts[0].Failed || !m[3].Parts[0].Failed || !m[4].Parts[0].Failed || m[5].Text != "only analyze" {
			t.Errorf("lost or duplicated receipts: %+v", m)
		}
		return core.Reply{Text: "done"}, nil
	})
	cfg := Config{DataDir: t.TempDir(), Model: model, Tools: tools, Policy: policy}
	e := mustOpen(t, cfg)
	waiting, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, "first request")
	if err != nil || waiting.ApprovalID == "" || reads.Load() != 1 {
		t.Fatal(waiting, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	state, err := e.Runs().Status(ctx, waiting.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Append(ctx, state.ID, "only analyze", Expect(state.Version)); err != nil {
		t.Fatal(err)
	}
	res, err := e.Runs().Wait(ctx, state.ID)
	if err != nil || res.State != "Succeeded" || reads.Load() != 1 || writes.Load() != 0 {
		t.Fatal(res, err, reads.Load(), writes.Load())
	}
}

func TestInstructionWhileWaitingForDelegate(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	session := mustCreate(t, e, SessionConfig{})
	run, err := session.Send(ctx, "initial", DelegateTo("default", "investigate"))
	if err != nil {
		t.Fatal(err)
	}
	child := calls.next(t, ctx, true)
	if _, err = e.Runs().Append(ctx, run.ID, "only analyze", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	main := calls.next(t, ctx, false)
	if last := main.req.Messages[len(main.req.Messages)-1]; last.Text != "only analyze" {
		t.Fatal(last)
	}
	select {
	case <-child.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("old delegate not stopped")
	}
	main.answer <- core.Reply{Text: "analysis"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" || result.Text != "analysis" {
		t.Fatal(result, err)
	}
}

func TestInstructionStopsNestedDelegatesAndWakesWait(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), MaxDepth: 2, Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport)})
	run, main := startAgentRun(t, ctx, e, calls)
	a := e.Agents()
	child, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "investigate"})
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, true)
	grandchild, err := a.Spawn(ctx, child.TaskID, SpawnOptions{Task: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	second := calls.next(t, ctx, true)
	args := raw(map[string]any{"instance_ids": []string{child.ID}, "timeout_ms": 300000})
	main.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("wait", "agent_wait", string(args))}}
	sub, err := e.Events().Subscribe(ctx, run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	for {
		ev, err := sub.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == "tool.running" && ev.TaskID == run.TaskID {
			break
		}
	}
	if _, err = e.Runs().Append(ctx, run.ID, "no more delegates", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	next := calls.next(t, ctx, false)
	if m := next.req.Messages; m[len(m)-1].Text != "no more delegates" {
		t.Fatal(m)
	}
	for _, old := range []agentTestCall{first, second} {
		select {
		case <-old.ctx.Done():
		case <-ctx.Done():
			t.Fatal("delegate still active")
		}
	}
	res, err := a.WaitAll(ctx, []string{child.ID, grandchild.ID})
	if err != nil || res[0].State != "Cancelled" || res[1].State != "Cancelled" {
		t.Fatal(res, err)
	}
	next.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}

func TestInstructionSupersedesApprovedWriteBeforeDispatch(t *testing.T) {
	fastApprovalReview(t)
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("routine local write")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, runner)
	bindApprovalModel(t, e)
	ref := approvalToolRef(t, "write_file")
	run, task := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, ref)
	approvalReviewAfterRecord = func() {
		if _, err := e.Runs().Append(t.Context(), run, "do not write", Expect(1)); err != nil {
			t.Fatal(err)
		}
	}
	result, err := e.Tools().Call(t.Context(), task, core.ToolCall{Tool: ref, Args: raw(map[string]string{"path": "a", "content": "x", "expected_version": "absent"})})
	if err != nil || result.State != "Denied" || runner.count() != 0 {
		t.Fatalf("obsolete dispatch: %+v, runner=%d, err=%v", result, runner.count(), err)
	}
	reviews, err := e.ApprovalReviews(t.Context(), run, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].ConsumedAt != nil || reviews.Items[0].FailureReason != "stale" {
		t.Fatalf("obsolete review: %+v, err=%v", reviews, err)
	}
}

func TestInstructionInvalidatesPendingApproval(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	tools := core.NewToolRegistry()
	var writes atomic.Int32
	def := core.ToolDef{Ref: core.ToolRef{Name: "replace", Version: "1"}, Description: "Replace", Schema: raw(map[string]string{"type": "object"})}
	if err := tools.Register(def, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		writes.Add(1)
		return raw("written"), nil
	}); err != nil {
		t.Fatal(err)
	}
	policy := core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "ask"}, nil
	})
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Tools: tools, Policy: policy})
	run, first := startAgentRun(t, ctx, e, calls)
	first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("write", "replace", "{}")}}
	status, err := waitUntil(ctx, e, func() (Run, bool, error) {
		status, err := e.Runs().Status(ctx, run.ID)
		return status, status.ApprovalID != "", err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Append(ctx, run.ID, "only analyze", Expect(status.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: status.ApprovalID, Choice: core.AllowOnce}, Expect(1)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("old permission accepted", err)
	}
	next := calls.next(t, ctx, false)
	m := next.req.Messages
	if writes.Load() != 0 || len(m) != 4 || !m[2].Parts[0].Failed || m[3].Text != "only analyze" {
		t.Fatalf("unexpected correction: %+v", m)
	}
	next.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
}
