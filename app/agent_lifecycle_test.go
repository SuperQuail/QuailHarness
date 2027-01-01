package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func countMessagesContaining(ms []core.Message, sub string) int {
	n := 0
	for _, m := range ms {
		if strings.Contains(m.Text, sub) {
			n++
		}
	}
	return n
}

func TestLifecycleCollectsFinishedBeforeNextRequest(t *testing.T) {
	ctx := integrationContext(t)
	proceed := map[string]chan struct{}{
		"goal-alpha": make(chan struct{}),
		"goal-beta":  make(chan struct{}),
		"goal-gamma": make(chan struct{}),
	}
	started := make(chan string, 8)
	rootStart := make(chan struct{})
	root2Continue := make(chan struct{})
	rootReqs := make(chan core.Request, 8)
	var mu sync.Mutex
	rootN := 0
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if !isChildRequest(req) {
			mu.Lock()
			rootN++
			n := rootN
			mu.Unlock()
			switch n {
			case 1:
				started <- "root"
				select {
				case <-rootStart:
				case <-ctx.Done():
					return core.Reply{}, ctx.Err()
				}
				return core.Reply{Calls: []core.ProposedCall{callForTest("root-list-1", "task_list", "{}")}}, nil
			case 2:
				rootReqs <- req
				select {
				case <-root2Continue:
				case <-ctx.Done():
					return core.Reply{}, ctx.Err()
				}
				return core.Reply{Calls: []core.ProposedCall{callForTest("root-list-2", "task_list", "{}")}}, nil
			default:
				rootReqs <- req
				return core.Reply{Text: "final-root"}, nil
			}
		}
		goal := ""
		for _, key := range []string{"goal-alpha", "goal-beta", "goal-gamma"} {
			if strings.Contains(req.Messages[0].Text, key+"-marker") {
				goal = key
				break
			}
		}
		if goal == "" {
			return core.Reply{}, errors.New("unexpected child request")
		}
		select {
		case started <- goal:
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		}
		select {
		case <-proceed[goal]:
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		}
		switch goal {
		case "goal-alpha":
			return core.Reply{Text: "alpha-ok-report"}, nil
		case "goal-beta":
			return core.Reply{}, errors.New("model provider HTTP 401: PRIVATE_CREDENTIAL")
		default:
			return core.Reply{Text: "gamma-later-report"}, nil
		}
	})
	e := mustOpen(t, Config{Model: model, Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Tasks), MaxParallel: 3, MaxChildren: 4})
	run, err := mustCreate(t, e, SessionConfig{}).Send(ctx, "parent task")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-started:
		if s != "root" {
			t.Fatalf("expected root start, got %s", s)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	a := e.Agents()
	ids := map[string]string{}
	for _, goal := range []string{"goal-alpha", "goal-beta", "goal-gamma"} {
		c, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: goal + "-marker inspect"})
		if err != nil {
			t.Fatal(err)
		}
		ids[goal] = c.ID
	}
	seen := map[string]bool{}
	for range 3 {
		select {
		case g := <-started:
			seen[g] = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if !seen["goal-alpha"] || !seen["goal-beta"] || !seen["goal-gamma"] {
		t.Fatalf("missing child dispatches: %v", seen)
	}
	// All three parallel slots are occupied.
	if _, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "goal-extra-marker"}); !errors.Is(err, core.ErrLimit) {
		t.Fatalf("MaxParallel not enforced: %v", err)
	}
	close(proceed["goal-alpha"])
	close(proceed["goal-beta"])
	outcomes, err := a.WaitAll(ctx, []string{ids["goal-alpha"], ids["goal-beta"]})
	if err != nil || outcomes[0].State != "Succeeded" || outcomes[1].State != "Failed" {
		t.Fatal(outcomes, err)
	}
	if outcomes[1].Reason != "model_auth" || !strings.Contains(string(raw(outcomes[1])), "model_auth") || strings.Contains(string(raw(outcomes[1])), "PRIVATE_CREDENTIAL") {
		t.Fatalf("unsafe or missing failure classification: %+v", outcomes[1])
	}
	close(rootStart)

	var req2 core.Request
	select {
	case req2 = <-rootReqs:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if countMessagesContaining(req2.Messages, "alpha-ok-report") != 1 ||
		!strings.Contains(string(raw(req2.Messages)), "model_auth") ||
		countMessagesContaining(req2.Messages, "gamma-later-report") != 0 ||
		strings.Contains(string(raw(req2.Messages)), "PRIVATE_CREDENTIAL") {
		t.Fatalf("next model request did not receive only finished child reports: %+v", req2.Messages)
	}
	close(proceed["goal-gamma"])
	if _, err := a.WaitAll(ctx, []string{ids["goal-gamma"]}); err != nil {
		t.Fatal(err)
	}
	close(root2Continue)
	var req3 core.Request
	select {
	case req3 = <-rootReqs:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if countMessagesContaining(req3.Messages, "alpha-ok-report") != 1 || countMessagesContaining(req3.Messages, "gamma-later-report") != 1 {
		t.Fatalf("delivery duplicated or dropped after third child finished: %+v", req3.Messages)
	}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Partial" || result.Text != "final-root" {
		t.Fatal(result, err)
	}
}

func TestLifecycleAgentWaitCursorAndDeliveryDedup(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, parent := startAgentRun(t, ctx, e, calls)
	a := e.Agents()
	childA, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "first child"})
	if err != nil {
		t.Fatal(err)
	}
	ca := calls.next(t, ctx, true)
	childB, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "second child"})
	if err != nil {
		t.Fatal(err)
	}
	cb := calls.next(t, ctx, true)

	ca.answer <- core.Reply{Text: "report-A-body"}
	if _, err := a.WaitAll(ctx, []string{childA.ID}); err != nil {
		t.Fatal(err)
	}
	waitDirect := func(args map[string]any) map[string]any {
		t.Helper()
		res, err := e.Tools().Call(ctx, run.TaskID, resourceCall("agent_wait", args))
		if err != nil || res.State != "Succeeded" {
			t.Fatalf("agent_wait failed: %+v %v", res, err)
		}
		out := map[string]any{}
		if err := decode(res.Data, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	w1 := waitDirect(map[string]any{"instance_ids": []string{childA.ID, childB.ID}, "cursor": 0, "timeout_ms": 2000})
	if w1["kind"] != "agent.finished" || w1["instance_id"] != childA.ID || w1["state"] != "Succeeded" || w1["report"] == nil {
		t.Fatal(w1)
	}
	cursor := int64(w1["cursor"].(float64))
	w2 := waitDirect(map[string]any{"instance_ids": []string{childA.ID, childB.ID}, "cursor": cursor, "timeout_ms": 20})
	if w2["timeout"] != true || w2["cursor"] != float64(cursor) || w2["report"] != nil {
		t.Fatal("timeout or cursor not preserved", w2)
	}
	if _, err := a.Result(ctx, childB.ID); !errors.Is(err, core.ErrBusy) {
		t.Fatal("wait ended still-running child", err)
	}
	// Single already-finished instance returns its terminal result even with a cursor past its finish event.
	w3 := waitDirect(map[string]any{"instance_ids": []string{childA.ID}, "cursor": cursor, "timeout_ms": 50})
	if w3["state"] != "Succeeded" || w3["kind"] != "agent.finished" || w3["report"] == nil {
		t.Fatal("single finished wait did not return immediately", w3)
	}
	cb.answer <- core.Reply{Text: "report-B-body"}
	if _, err := a.WaitAll(ctx, []string{childB.ID}); err != nil {
		t.Fatal(err)
	}
	w4 := waitDirect(map[string]any{"instance_ids": []string{childA.ID, childB.ID}, "cursor": cursor, "timeout_ms": 2000})
	if w4["instance_id"] != childB.ID || w4["state"] != "Succeeded" || w4["report"] == nil {
		t.Fatalf("multi cursor blocked on other child or skipped B: %v", w4)
	}

	// Checkpointing f.Delivered once makes later waits skip the report body.
	f, err := read[executionFrame](ctx, e, "frames", run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := read[taskRow](ctx, e, "tasks", run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	more, err := e.collectFinished(ctx, pt, &f)
	if err != nil || !more {
		t.Fatal("first non-blocking collect did not deliver terminal children", more, err)
	}
	msgCount := len(f.Messages)
	if more, err = e.collectFinished(ctx, pt, &f); err != nil || more || len(f.Messages) != msgCount {
		t.Fatal("repeated collect duplicated reports", more, err)
	}
	w5 := waitDirect(map[string]any{"instance_ids": []string{childA.ID}, "cursor": 0, "timeout_ms": 50})
	if w5["already_delivered"] != true || w5["report"] != nil || w5["state"] != "Succeeded" {
		t.Fatal("agent_wait re-injected an already-delivered report", w5)
	}

	parent.answer <- core.Reply{Text: "draft"}
	summary := calls.next(t, ctx, false)
	summary.answer <- core.Reply{Text: "summary-done"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
}

func TestLifecycleSendStateValidationAndFeedback(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, parent := startAgentRun(t, ctx, e, calls)
	a := e.Agents()
	child, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	ca := calls.next(t, ctx, true)
	if _, err := (agentsService{e}).send(ctx, "other-parent", child.ID, "hi", "hi"); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("identity check did not precede state: %v", err)
	}
	if rec, err := a.Send(ctx, child.ID, "while running"); err != nil || rec.State != "Accepted" {
		t.Fatal(rec, err)
	}
	ca.answer <- core.Reply{Text: "first draft"}
	caNext := calls.next(t, ctx, true)
	caNext.answer <- core.Reply{Text: "finished report"}
	if _, err := a.WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	before, err := read[taskRow](ctx, e, "tasks", child.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	// Terminal state wins over stale version and reports public state/reason.
	_, err = a.Send(ctx, child.ID, "too late", Expect(1))
	var sendErr *ChildSendError
	if !errors.As(err, &sendErr) || !errors.Is(err, core.ErrConflict) || sendErr.State != "Succeeded" || sendErr.Reason != "child_terminal" {
		t.Fatalf("unexpected terminal send error: %#v %v", sendErr, err)
	}
	if _, err := (agentsService{e}).send(ctx, "other-parent", child.ID, "too late", "too late"); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("terminal non-parent send leaked state: %v", err)
	}
	res, err := e.Tools().Call(ctx, run.TaskID, resourceCall("agent_send", map[string]any{"instance_id": child.ID, "text": "follow up"}))
	if err != nil || res.State != "Failed" || res.Failure == nil || res.Failure.Code != "child_terminal" {
		t.Fatal(res, err)
	}
	feedback := map[string]string{}
	if decode(res.Data, &feedback) != nil || feedback["state"] != "Succeeded" || feedback["reason"] != "child_terminal" || feedback["next"] == "" {
		t.Fatalf("agent_send rejection lacked terminal feedback: %s", res.Data)
	}
	after, err := read[taskRow](ctx, e, "tasks", child.TaskID)
	if err != nil || len(after.Inbox) != len(before.Inbox) {
		t.Fatal("rejected message entered child inbox", err)
	}
	parent.answer <- core.Reply{Text: "draft"}
	summary := calls.next(t, ctx, false)
	summary.answer <- core.Reply{Text: "summary"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
}

func TestLifecycleParallelReleaseAndCumulativeLimit(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Tasks), MaxParallel: 1, MaxChildren: 2})
	run, parent := startAgentRun(t, ctx, e, calls)
	a := e.Agents()
	first, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "one"})
	if err != nil {
		t.Fatal(err)
	}
	oneCall := calls.next(t, ctx, true)
	if _, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "over-parallel"}); !errors.Is(err, core.ErrLimit) {
		t.Fatalf("parallel limit not applied: %v", err)
	}
	oneCall.answer <- core.Reply{Text: "first report"}
	if _, err := a.WaitAll(ctx, []string{first.ID}); err != nil {
		t.Fatal(err)
	}
	second, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "two"})
	if err != nil || second.ID == first.ID {
		t.Fatalf("finished child did not release parallel slot: %+v %v", second, err)
	}
	twoCall := calls.next(t, ctx, true)
	twoCall.answer <- core.Reply{Text: "second report"}
	if _, err := a.WaitAll(ctx, []string{second.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "over-cumulative"}); !errors.Is(err, core.ErrLimit) {
		t.Fatalf("cumulative MaxChildren not applied after terminal children: %v", err)
	}
	children, err := a.List(ctx, run.TaskID)
	if err != nil || len(children) != 2 {
		t.Fatal("original child records not preserved", children, err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "second report", "Succeeded")
}

func TestLifecycleSpawnModelPreflightAndPublicCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"disabled", fmt.Errorf("wrap: %w", ErrModelDisabled), "model_disabled"},
		{"missing", fmt.Errorf("wrap: %w", ErrModelMissing), "model_missing"},
		{"overflow", core.ErrContextOverflow, "context_exceeded"},
		{"budget", core.ErrBudgetExceeded, "budget_exceeded"},
		{"http401", errors.New("model provider HTTP 401: secret-body"), "model_auth"},
		{"http403", errors.New("gateway HTTP 403"), "model_auth"},
		{"http429", errors.New("model provider HTTP 429: retry-after"), "model_rate_limit"},
		{"not5030", errors.New("model provider HTTP 5030"), "operation_failed"},
		{"streamauth", errors.New("model provider returned an error: authentication"), "model_auth"},
		{"streamrate", errors.New("model provider returned an error: rate_limit"), "model_rate_limit"},
		{"streamctx", errors.New("model provider returned an error: context_length"), "context_exceeded"},
		{"transport", errors.New("model transport: dial tcp: PRIVATE_HOST"), "model_connection"},
		{"unknown", errors.New("raw failure Bearer sk-private"), "operation_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := publicError(tc.err); got != tc.want {
				t.Fatalf("publicError(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
	if code := publicError(&ChildSendError{State: "Failed", Reason: "injected-code"}); code != "conflict" {
		t.Fatal("untrusted ChildSendError code not bounded", code)
	}

	ctx := integrationContext(t)
	calls := make(agentTestModel)
	var resolverCalls atomic.Int32
	models := ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
		resolverCalls.Add(1)
		switch id {
		case "disabled-model":
			return nil, ErrModelDisabled
		case "missing-model":
			return nil, core.ErrNotFound
		}
		return nil, core.ErrNotFound
	})
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Models: models, Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Tasks)})
	disabledProf, err := e.Agents().SaveProfile(ctx, Profile{Name: "custom-disabled", ModelID: "disabled-model", Toolset: toolset.None()})
	if err != nil {
		t.Fatal(err)
	}
	missingProf, err := e.Agents().SaveProfile(ctx, Profile{Name: "custom-missing", ModelID: "missing-model", Toolset: toolset.None()})
	if err != nil {
		t.Fatal(err)
	}
	s := mustCreate(t, e, SessionConfig{Delegates: []Delegate{
		{ProfileID: disabledProf.ID, When: "test disabled model"},
		{ProfileID: missingProf.ID, When: "test missing model"},
	}})
	run, err := s.Send(ctx, "start")
	if err != nil {
		t.Fatal(err)
	}
	_ = calls.next(t, ctx, false)
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{ProfileID: disabledProf.ID, Task: "x"}); !errors.Is(err, ErrModelDisabled) || publicError(err) != "model_disabled" {
		t.Fatalf("disabled model spawn error: %v", err)
	}
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{ProfileID: missingProf.ID, Task: "x"}); !errors.Is(err, ErrModelMissing) || publicError(err) != "model_missing" {
		t.Fatalf("missing model spawn error: %v", err)
	}
	spawnTool, err := e.Tools().Call(ctx, run.TaskID, resourceCall("agent_spawn", map[string]any{"role": "custom-disabled", "task": "x"}))
	if err != nil || spawnTool.State != "Failed" || spawnTool.Failure == nil || spawnTool.Failure.Code != "model_disabled" {
		t.Fatal(spawnTool, err)
	}
	if st, err := e.Runs().Status(ctx, run.ID); err != nil {
		t.Fatal(err)
	} else if _, err := e.Runs().Cancel(ctx, run.ID, "stop", Expect(st.Version)); err != nil {
		t.Fatal(err)
	}
	before := resolverCalls.Load()
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{ProfileID: disabledProf.ID, Task: "x"}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("cancelled run spawn error: %v", err)
	}
	if resolverCalls.Load() != before {
		t.Fatal("model resolver/credentials consulted before admission authorization")
	}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Cancelled" {
		t.Fatal(res, err)
	}
}

func TestLifecycleDeliveryCheckpointRestart(t *testing.T) {
	ctx := integrationContext(t)
	dir := t.TempDir()
	calls1 := make(agentTestModel)
	cfg := Config{DataDir: dir, Model: core.ModelFunc(calls1.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Questions)}
	e := mustOpen(t, cfg)
	run, parent := startAgentRun(t, ctx, e, calls1)
	a := e.Agents()
	child, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "persist report"})
	if err != nil {
		t.Fatal(err)
	}
	cc := calls1.next(t, ctx, true)
	cc.answer <- core.Reply{Text: "restart-report-body"}
	if _, err := a.WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	parent.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("pre-restart-question", "ask_user", string(raw(map[string]string{"question": "Which case?"})))}}
	if blocked, err := e.waitRun(ctx, run.ID, true); err != nil || blocked.WaitReason != "input" {
		t.Fatal(blocked, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	calls2 := make(agentTestModel)
	cfg.Model = core.ModelFunc(calls2.generate)
	e2 := mustOpen(t, cfg)
	if st, err := e2.Runs().Status(ctx, run.ID); err != nil {
		t.Fatal(err)
	} else if _, err := e2.Runs().Append(ctx, run.ID, "next", Expect(st.Version)); err != nil {
		t.Fatal(err)
	}
	next := calls2.next(t, ctx, false)
	if countMessagesContaining(next.req.Messages, "restart-report-body") != 1 {
		t.Fatalf("restart did not deliver pending child report once: %+v", next.req.Messages)
	}
	waitArgs := string(raw(map[string]any{"instance_ids": []string{child.ID}, "timeout_ms": 500}))
	next.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("post-restart-wait", "agent_wait", waitArgs)}}
	afterWait := calls2.next(t, ctx, false)
	foundAlready := false
	for _, m := range afterWait.req.Messages {
		if strings.Contains(m.Text, "already_delivered") {
			foundAlready = true
			if strings.Contains(m.Text, "restart-report-body") {
				t.Fatal("agent_wait tool output duplicated report body", m.Text)
			}
		}
	}
	if !foundAlready || countMessagesContaining(afterWait.req.Messages, "restart-report-body") != 1 {
		t.Fatalf("delivery checkpoint not reused after agent_wait: %+v", afterWait.req.Messages)
	}
	afterWait.answer <- core.Reply{Text: "restarted-done"}
	if res, err := e2.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" || res.Text != "restarted-done" {
		t.Fatal(res, err)
	}
}

func TestLifecycleChildStepTextEvent(t *testing.T) {
	ctx := integrationContext(t)
	goRoot := make(chan struct{})
	var childStep atomic.Int32
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if !isChildRequest(req) {
			select {
			case <-goRoot:
				return core.Reply{Text: "root-final"}, nil
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			}
		}
		if childStep.Add(1) == 1 {
			return core.Reply{Text: "child prose step", Calls: []core.ProposedCall{callForTest("child-list", "task_list", "{}")}}, nil
		}
		return core.Reply{Text: "child final conclusion"}, nil
	})
	e := mustOpen(t, Config{Model: model, MaxDepth: 2, Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Tasks)})
	run, err := mustCreate(t, e, SessionConfig{}).Send(ctx, "root goal")
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "use task_list then report"})
	if err != nil {
		t.Fatal(err)
	}
	close(goRoot)
	if _, err := e.Agents().WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	events, err := list[Event](ctx, e, "events:"+run.ID)
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	for _, ev := range events {
		if ev.Kind != "model.step_text" {
			continue
		}
		steps++
		if ev.InstanceID != child.ID || !strings.Contains(string(ev.Data), "child prose step") {
			t.Fatalf("unexpected child step_text event: %+v", ev)
		}
	}
	if steps != 1 {
		t.Fatalf("model.step_text count = %d, want 1", steps)
	}
}
