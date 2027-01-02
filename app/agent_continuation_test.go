package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	reviewpkg "github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func stoppedAgent(t *testing.T, ctx context.Context, e *Engine, calls agentTestModel, run Run) Child {
	t.Helper()
	a := e.Agents()
	child, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect the original issue", Isolation: "read_only"})
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, true)
	if _, err = a.Send(ctx, child.ID, "private prior instruction"); err != nil {
		t.Fatal(err)
	}
	first.answer <- core.Reply{Text: "superseded"}
	last := calls.next(t, ctx, true)
	if countMessagesContaining(last.req.Messages, "private prior instruction") != 1 {
		t.Fatal(last.req.Messages)
	}
	if rec, err := a.Interrupt(ctx, child.ID, ""); err != nil || rec.State != "Cancelled" {
		t.Fatal(rec, err)
	}
	if !errors.Is(last.ctx.Err(), context.Canceled) {
		t.Fatal("worker still running")
	}
	return child
}

func followupFor(t *testing.T, ctx context.Context, s *Session, run Run, child Child) (AgentFollowup, int64) {
	t.Helper()
	rows, err := s.SessionActivity(ctx, []string{run.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.TaskID == child.TaskID && row.Agent != nil {
			if row.State != "Cancelled" || !row.Agent.CanContinue || row.Agent.SessionVersion < 1 {
				t.Fatalf("stopped agent: %+v %+v", row, row.Agent)
			}
			return AgentFollowup{RunID: run.ID, TaskID: child.TaskID, SessionVersion: row.Agent.SessionVersion, Text: "private next instruction"}, row.Agent.Version
		}
	}
	t.Fatal("no stopped agent")
	return AgentFollowup{}, 0
}

func TestAgentContinuationActive(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, parent := startAgentRun(t, ctx, e, calls)
	child := stoppedAgent(t, ctx, e, calls, run)
	s, err := e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	in, v := followupFor(t, ctx, s, run, child)
	stale := in
	stale.SessionVersion++
	if _, err = s.ContinueAgent(ctx, stale, Expect(v)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("session version", err)
	}
	if _, err = s.ContinueAgent(ctx, in, Expect(v+1)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("task version", err)
	}
	if _, err = s.ContinueAgent(context.WithValue(ctx, childIdentity{}, child.ID), in, Expect(v)); !errors.Is(err, core.ErrDenied) {
		t.Fatal("model origin", err)
	}
	other := mustCreate(t, e, SessionConfig{})
	wrong := in
	wrong.SessionVersion = other.Version
	if _, err = other.ContinueAgent(ctx, wrong, Expect(v)); !errors.Is(err, core.ErrDenied) {
		t.Fatal("session origin", err)
	}
	opts := []Option{Key("explicit-followup"), Expect(v)}
	to, err := s.ContinueAgent(ctx, in, opts...)
	if err != nil || to.RunID != run.ID || to.TaskID == child.TaskID {
		t.Fatal(to, err)
	}
	if task, err := e.Tasks().Get(ctx, to.TaskID); err != nil || task.State != "Running" {
		t.Fatal(task, err)
	}
	next := calls.next(t, ctx, true)
	if countMessagesContaining(next.req.Messages, "private prior instruction") != 1 || countMessagesContaining(next.req.Messages, in.Text) != 1 || countMessagesContaining(next.req.Messages, "inspect the original issue") != 1 {
		t.Fatal(next.req.Messages)
	}
	if again, err := s.ContinueAgent(ctx, in, opts...); err != nil || again != to {
		t.Fatal("replay", again, err)
	}
	if _, err = s.ContinueAgent(ctx, in, Key("another"), Expect(v)); err == nil {
		t.Fatal("branched a stopped attempt twice")
	}
	detail, err := s.AgentDetail(ctx, to.RunID, to.TaskID)
	if err != nil || len(detail.Messages) != 2 || detail.Messages[0].Text != "private prior instruction" || detail.Messages[1].Text != in.Text {
		t.Fatal(detail.Messages, err)
	}
	if previous, err := e.Agents().Result(ctx, child.ID); err != nil || previous.State != "Cancelled" || previous.Reason != "user_stopped" {
		t.Fatal(previous, err)
	}
	next.answer <- core.Reply{Text: "resolved issue"}
	row, err := read[taskRow](ctx, e, "tasks", to.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Agents().WaitAll(ctx, []string{row.InstanceID}); err != nil {
		t.Fatal(err)
	}
	parent.answer <- core.Reply{Text: "draft"}
	summary := calls.next(t, ctx, false)
	if countMessagesContaining(summary.req.Messages, "resolved issue") != 1 || countMessagesContaining(summary.req.Messages, "private ") != 0 {
		t.Fatal(summary.req.Messages)
	}
	summary.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
}

func TestAgentContinuationIdleRestart(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Questions)}
	e := mustOpen(t, cfg)
	run, parent := startAgentRun(t, ctx, e, calls)
	child := stoppedAgent(t, ctx, e, calls, run)
	finishAgentRun(t, ctx, e, calls, run, parent, "user_stopped", "Partial")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err := e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Messages(ctx, Page{})
	if err != nil {
		t.Fatal(err)
	}
	in, v := followupFor(t, ctx, s, run, child)
	opts := []Option{Key("restart-followup"), Expect(v)}
	to, err := s.ContinueAgent(ctx, in, opts...)
	if err != nil || to.RunID == run.ID || to.TaskID == child.TaskID {
		t.Fatal(to, err)
	}
	next := calls.next(t, ctx, true)
	if countMessagesContaining(next.req.Messages, "private prior instruction") != 1 || countMessagesContaining(next.req.Messages, in.Text) != 1 {
		t.Fatal(next.req.Messages)
	}
	st, err := e.Runs().Status(ctx, to.RunID)
	if err != nil || !st.ChildConversation || st.State != "Running" || st.TaskID == to.TaskID {
		t.Fatal(st, err)
	}
	if _, err := e.Runs().Append(ctx, to.RunID, "misdirected parent input", Expect(st.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	next.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("private-question", "ask_user", `{"question":"Which case?","choices":["a","b"],"blocking":true}`)}}
	if blocked, err := e.waitRun(ctx, to.RunID, true); err != nil || blocked.WaitReason != "input" {
		t.Fatal(blocked, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if active, err := e.Runs().Status(ctx, to.RunID); err != nil || active.State != "Running" || !active.ChildConversation {
		t.Fatal(active, err)
	}
	if blocked, err := e.waitRun(ctx, to.RunID, true); err != nil || blocked.WaitReason != "input" {
		t.Fatal(blocked, err)
	}
	question, err := s.SessionActivity(ctx, []string{run.ID})
	if err != nil {
		t.Fatal(err)
	}
	var pending bool
	for _, row := range question {
		if row.Name == "ask_user" && row.TaskID == to.TaskID && row.State == "Pending" && string(row.Args) == `{"question":"Which case?","choices":["a","b"]}` && len(row.Result) == 0 {
			pending = true
		}
	}
	if !pending {
		t.Fatal(question)
	}
	st, err = e.Runs().Status(ctx, to.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Append(ctx, to.RunID, "private answer", Expect(st.Version)); err != nil {
		t.Fatal(err)
	}
	afterQuestion := calls.next(t, ctx, true)
	if !strings.Contains(string(raw(afterQuestion.req.Messages)), "private answer") {
		t.Fatal(afterQuestion.req.Messages)
	}
	afterQuestion.answer <- core.Reply{Text: "private response"}
	if res, err := e.Runs().Wait(ctx, to.RunID); err != nil || res.State != "Succeeded" || res.Text != "" || res.Message != nil {
		t.Fatal(res, err)
	}
	after, err := s.Messages(ctx, Page{})
	if err != nil || string(raw(before)) != string(raw(after)) {
		t.Fatal("main history changed", after, err)
	}
	if again, err := s.ContinueAgent(ctx, in, opts...); err != nil || again != to {
		t.Fatal("replay after completion", again, err)
	}
	rows, err := s.SessionActivity(ctx, []string{run.ID})
	if err != nil {
		t.Fatal(err)
	}
	root, err := s.sessionActivity(ctx, []string{run.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range root {
		if row.RunID != run.ID || row.TaskID != run.TaskID {
			t.Fatal("private data in root projection", row)
		}
	}
	if strings.Contains(string(raw(rows)), "private answer") || strings.Contains(string(raw(rows)), "Which case?") {
		t.Fatal("private answer or obsolete prompt leaked", rows)
	}
	var old, new bool
	for _, row := range rows {
		if row.Agent == nil {
			continue
		}
		if row.TaskID == child.TaskID {
			old = !row.Agent.CanContinue && row.State == "Cancelled"
		}
		if row.TaskID == to.TaskID {
			new = row.State == "Succeeded"
		}
	}
	if !old || !new || strings.Contains(string(raw(rows)), in.Text) {
		t.Fatalf("activity projection: %+v", rows)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.ContinueAgent(ctx, in, opts...); err != nil || again != to {
		t.Fatal("replay after restart", again, err)
	}
	if _, err = s.Send(ctx, "next parent message"); err != nil {
		t.Fatal(err)
	}
	if req := calls.next(t, ctx, false); countMessagesContaining(req.req.Messages, "private ") != 0 {
		t.Fatal("private data in main history", req.req.Messages)
	}
}

func TestAgentRunStopAndFollowupAfterRestart(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Tasks)}
	e := mustOpen(t, cfg)
	run, parent := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect after restart"})
	if err != nil {
		t.Fatal(err)
	}
	current := calls.next(t, ctx, true)
	if _, err = e.Agents().Send(ctx, child.ID, "private unfinished work"); err != nil {
		t.Fatal(err)
	}
	st, err := e.Runs().Status(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := e.Runs().Cancel(ctx, run.ID, "stop", Expect(st.Version)); err != nil || rec.State != "CancelRequested" {
		t.Fatal(rec, err)
	}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Cancelled" || parent.ctx.Err() == nil || current.ctx.Err() == nil {
		t.Fatal("main stop did not stop its workers", res, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	r, err := e.Runs().Status(ctx, run.ID)
	if err != nil || r.State != "Cancelled" {
		t.Fatal(r, err)
	}
	s, err := e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	agents, err := e.Agents().List(ctx, run.TaskID)
	if err != nil || len(agents) != 1 || agents[0].State != "Cancelled" {
		t.Fatal(agents, err)
	}
	result, err := e.Agents().Result(ctx, child.ID)
	if err != nil || result.State != "Cancelled" || result.Reason != "user_stopped" {
		t.Fatal(result, err)
	}
	task, err := e.Tasks().Get(ctx, child.TaskID)
	if err != nil || task.State != "Cancelled" || task.WaitReason != "" {
		t.Fatal(task, err)
	}
	if _, err := e.Agents().Send(ctx, child.ID, "continue", Expect(task.Version)); err == nil {
		t.Fatal("delivered an instruction to a stopped worker")
	}
	in, version := followupFor(t, ctx, s, run, child)
	to, err := s.ContinueAgent(ctx, in, Expect(version))
	if err != nil || to.RunID == run.ID || to.TaskID == child.TaskID {
		t.Fatal(to, err)
	}
	newChild := calls.next(t, ctx, true)
	if countMessagesContaining(newChild.req.Messages, "private unfinished work") != 1 || countMessagesContaining(newChild.req.Messages, in.Text) != 1 {
		t.Fatal(newChild.req.Messages)
	}
	newChild.answer <- core.Reply{Text: "settled"}
	if res, err := e.Runs().Wait(ctx, to.RunID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	next, err := s.Send(ctx, "continue")
	if err != nil || next.ID == run.ID || next.TaskID == run.TaskID || next.ID == to.RunID {
		t.Fatal(next, err)
	}
	main := calls.next(t, ctx, false)
	if countMessagesContaining(main.req.Messages, "parent request") != 1 || countMessagesContaining(main.req.Messages, "private ") != 0 {
		t.Fatal(main.req.Messages)
	}
	main.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, next.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	if st, err := e.Runs().Status(ctx, run.ID); err != nil || st.State != "Cancelled" || st.Version != r.Version {
		t.Fatal("modified stopped run", st, err)
	}
}

func TestAgentContinuationReceiptsAndPolicy(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	var denied atomic.Bool
	policy := core.AuthorizeFunc(func(_ context.Context, target core.ToolContext) (core.Decision, error) {
		if denied.Load() && target.Call.Tool.Name == "agent_spawn" {
			return core.Decision{Verdict: "deny"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	e := mustOpen(t, Config{Policy: policy, Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Tasks)})
	run, parent := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect one receipt", Isolation: "read_only"})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true).answer <- core.Reply{Text: "earlier step", Calls: []core.ProposedCall{callForTest("one-call", "task_list", "{}")}}
	calls.next(t, ctx, true)
	if _, err = e.Agents().Interrupt(ctx, child.ID, ""); err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	in, v := followupFor(t, ctx, s, run, child)
	e.displayOnly.Store(s.ID, in.SessionVersion)
	if _, err = s.ContinueAgent(ctx, in, Expect(v)); !errors.Is(err, ErrHistoryOnly) {
		t.Fatal(err)
	}
	e.displayOnly.Delete(s.ID)
	denied.Store(true)
	if _, err = s.ContinueAgent(ctx, in, Expect(v)); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	denied.Store(false)
	receipts, err := list[callRow](ctx, e, "tool_calls")
	if err != nil || len(receipts) != 1 || receipts[0].Result.State != "Succeeded" {
		t.Fatal(receipts, err)
	}
	rec := receipts[0]
	writeState := func(state string) {
		rec.Result.State = state
		if er := e.update(ctx, func(tx Transaction) error { return put(tx, "tool_calls", rec.Result.CallID, rec) }); er != nil {
			t.Fatal(er)
		}
	}
	writeState("Unknown")
	if _, err = s.ContinueAgent(ctx, in, Expect(v)); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("lost receipt incorrectly revived", err)
	}
	writeState("Succeeded")
	to, err := s.ContinueAgent(ctx, in, Expect(v))
	if err != nil {
		t.Fatal(err)
	}
	next := calls.next(t, ctx, true)
	if countMessagesContaining(next.req.Messages, "task_list dispatch=Succeeded") != 1 || countMessagesContaining(next.req.Messages, "earlier step") != 1 {
		t.Fatal(next.req.Messages)
	}
	task, err := read[taskRow](ctx, e, "tasks", to.TaskID)
	if err != nil || task.Mode != core.ReadOnly || hasWrites(task.Tools) {
		t.Fatal(task, err)
	}
	next.answer <- core.Reply{Text: "receipt confirmed"}
	if _, err = e.Agents().WaitAll(ctx, []string{task.InstanceID}); err != nil {
		t.Fatal(err)
	}
	if receipts, err = list[callRow](ctx, e, "tool_calls"); err != nil || len(receipts) != 1 {
		t.Fatal("tool replay", receipts, err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "receipt confirmed", "Succeeded")
}

func TestAgentFollowupReview(t *testing.T) {
	for _, isolation := range []string{"read_only", ""} {
		t.Run("isolation="+isolation, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			var switched atomic.Bool
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
				approvalAllow("initial delegation"),
				approvalEach(func(int) (core.Reply, error) {
					return core.Reply{Text: approvalJSON("deny", "high", "reject this delegation")}, nil
				}),
				approvalAsk("medium", "verify delegation"),
				approvalEach(func(int) (core.Reply, error) {
					switched.Store(true)
					return core.Reply{Text: approvalJSON("allow", "low", "stale decision")}, nil
				}),
				approvalAllow("new decision"),
			}}
			e := mustOpen(t, Config{
				Model: core.ModelFunc(calls.generate), ModelID: "main-model", Mode: core.AutoApprove,
				Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Tasks),
				Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
					if id == "reviewer" {
						return reviewer, nil
					}
					return nil, core.ErrNotFound
				}),
				ApprovalModelID: func() string {
					if switched.Load() {
						return "changed"
					}
					return "reviewer"
				},
			})
			run, parent := startAgentRun(t, ctx, e, calls)
			child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "check progress", Isolation: isolation})
			if err != nil {
				t.Fatal(err)
			}
			calls.next(t, ctx, true)
			if _, err = e.Agents().Interrupt(ctx, child.ID, ""); err != nil {
				t.Fatal(err)
			}
			s, err := e.Sessions().Get(ctx, run.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			in, v := followupFor(t, ctx, s, run, child)
			for _, want := range []error{core.ErrDenied, core.ErrReviewRequired, errApprovalReviewFailed} {
				if _, err := s.ContinueAgent(ctx, in, Expect(v)); !errors.Is(err, want) {
					t.Fatalf("want %v, got %v", want, err)
				}
				if all, err := e.Agents().List(ctx, run.TaskID); err != nil || len(all) != 1 || all[0].State != "Cancelled" {
					t.Fatal("rejected request created work", all, err)
				}
			}
			switched.Store(false)
			opts := []Option{Expect(v), Key("fresh-reviewed-send")}
			to, err := s.ContinueAgent(ctx, in, opts...)
			if err != nil {
				t.Fatal(err)
			}
			if replay, err := s.ContinueAgent(ctx, in, opts...); err != nil || replay != to || reviewer.count() != 5 {
				t.Fatal("replayed approval or dispatch", replay, err, reviewer.count())
			}
			next := calls.next(t, ctx, true)
			task, err := read[taskRow](ctx, e, "tasks", to.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			const correction = "private correction"
			if _, err := e.Agents().Send(ctx, task.InstanceID, correction, Expect(task.Version)); err != nil {
				t.Fatal(err)
			}
			next.answer <- core.Reply{Text: "intermediate"}
			updated := calls.next(t, ctx, true)
			updated.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("fresh-check", "agent_progress", `{"text":"progress reviewed"}`)}}
			last := calls.next(t, ctx, true)
			if reviewer.count() != 6 {
				t.Fatalf("review count %d, expected a separate tool review", reviewer.count())
			}
			for i := 1; i < reviewer.count(); i++ {
				var ev reviewpkg.Evidence
				if err := decode([]byte(reviewer.request(i).Messages[0].Text), &ev); err != nil {
					t.Fatal(err)
				}
				latest, tool := in.Text, "agent_spawn"
				if i == 5 {
					latest, tool = correction, "agent_progress"
				}
				if len(ev.Users.Items) == 0 || ev.Users.Items[len(ev.Users.Items)-1].Text != latest || ev.Tool.Name != tool ||
					(isolation == "read_only" && ev.Mode != core.ReadOnly) {
					t.Fatal("wrong followup authorization", i, ev.Users, ev.Mode, ev.Tool.Name)
				}
			}
			reviews, err := list[ApprovalReview](ctx, e, "approval_reviews")
			consumed, stale := 0, 0
			for _, rv := range reviews {
				if rv.ConsumedAt != nil {
					consumed++
				}
				if rv.FailureReason == "stale" {
					stale++
				}
			}
			if err != nil || len(reviews) != 6 || consumed != 3 || stale != 1 {
				t.Fatal("approval audit", len(reviews), consumed, stale, err)
			}
			parent.answer <- core.Reply{Text: "read progress"}
			progress := calls.next(t, ctx, false)
			if countMessagesContaining(progress.req.Messages, "progress reviewed") != 1 ||
				countMessagesContaining(progress.req.Messages, in.Text) != 0 || countMessagesContaining(progress.req.Messages, correction) != 0 {
				t.Fatal("parent must receive only the declared progress")
			}
			last.answer <- core.Reply{Text: "new report"}
			if _, err := e.Agents().WaitAll(ctx, []string{task.InstanceID}); err != nil {
				t.Fatal(err)
			}
			finishAgentRun(t, ctx, e, calls, run, progress, "new report", "Succeeded")
			if _, err := read[[]approvalUserInputRecord](ctx, e, "user_inputs:"+s.ID, "log"); !errors.Is(err, core.ErrNotFound) {
				t.Fatal("private instructions persisted as session authority", err)
			}
		})
	}
}

func TestAgentFollowupContextBounds(t *testing.T) {
	exit := int64(5)
	receipt := activityReceipt{Call: core.ToolCall{Tool: core.ToolRef{Name: "exec_command"}}, Result: core.ToolResult{State: "Succeeded"}, Job: jobReply{State: "Exited", Exit: &exit, jobCheckpoint: jobCheckpoint{TimedOut: true}}}
	label, err := priorToolState(nil, "call", receipt)
	if err != nil || label != "exec_command dispatch=Succeeded job=Exited exit_code=5 timed_out=true" {
		t.Fatal(label, err)
	}
	receipt.Job = jobReply{State: "Running"}
	pending, err := priorToolState(nil, "call", receipt)
	if err != nil || !strings.Contains(pending, "verify_outcome=true") {
		t.Fatal(pending, err)
	}
	lines := []AgentLine{{Sender: "user", Text: strings.Repeat("历史", 20000)}, {Sender: "text", Text: "latest visible message"}}
	history := followupContext(lines, []string{label, pending}, 1024)
	if !utf8.ValidString(history) || len(history) > 1350 || !strings.Contains(history, "latest visible message") || !strings.Contains(history, `"truncated":true`) {
		t.Fatal(history)
	}
}

func TestAgentRecoveryIgnoresOrphan(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport)}
	e := mustOpen(t, cfg)
	run, parent := startAgentRun(t, ctx, e, calls)
	child := stoppedAgent(t, ctx, e, calls, run)
	finishAgentRun(t, ctx, e, calls, run, parent, "user_stopped", "Partial")
	// Simulate an old database with a terminal parent and stale worker rows.
	if err := e.update(ctx, func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", child.TaskID)
		if err != nil {
			return err
		}
		c, err := get[childRow](tx, "instances", child.ID)
		if err != nil {
			return err
		}
		task.State, task.Cancel = "Running", false
		c.State, c.CancelOrigin, c.Result = "Running", "", ChildResult{}
		if err = put(tx, "tasks", task.ID, task); err != nil {
			return err
		}
		return put(tx, "instances", c.ID, c)
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	e.mu.Lock()
	running := e.workers[child.TaskID] != nil
	e.mu.Unlock()
	if running {
		t.Fatal("launched orphaned child")
	}
	if res, err := e.Agents().Result(ctx, child.ID); !errors.Is(err, core.ErrOutcomeUnknown) || res.State != "Unknown" {
		t.Fatal(res, err)
	}
	if task, err := e.Tasks().Get(ctx, child.TaskID); err != nil || task.State != "Unknown" {
		t.Fatal(task, err)
	}
}

func TestAgentFailedAdmissionRecovery(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.Tasks, toolset.Questions)}
	e := mustOpen(t, cfg)
	run, parent := startAgentRun(t, ctx, e, calls)
	parent.answer <- core.Reply{Calls: []core.ProposedCall{
		callForTest("question", "ask_user", string(raw(map[string]string{"question": "Which case?"}))),
		callForTest("abandoned-call", "task_list", "{}"),
	}}
	if blocked, err := e.waitRun(ctx, run.ID, true); err != nil || blocked.WaitReason != "input" {
		t.Fatal(blocked, err)
	}
	// Crash during failure cleanup after admission was sealed. The pending
	// proposal is abandoned even though its old frame still contains a call.
	if err := e.update(ctx, func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", run.TaskID)
		if err != nil {
			return err
		}
		task.State, task.WaitReason = "Committing", "failed_attempt"
		return put(tx, "tasks", task.ID, task)
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Unknown" {
		t.Fatal(result, err)
	}
	if task, err := e.Tasks().Get(ctx, run.TaskID); err != nil || task.State != "Unknown" || task.WaitReason != "" {
		t.Fatal(task, err)
	}
	if receipts, err := list[callRow](ctx, e, "tool_calls"); err != nil || len(receipts) != 1 || receipts[0].Call.Tool.Name != "ask_user" {
		t.Fatal(receipts, err)
	}
	s, err := e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, "new request"); err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, false)
}
