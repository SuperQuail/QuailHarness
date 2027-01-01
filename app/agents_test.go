package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

// Each Generate blocks until the test answers that exact call. Both channel
// operations observe cancellation, so a failed assertion cannot strand Close.
type agentTestCall struct {
	ctx    context.Context
	req    core.Request
	answer chan core.Reply
}

type agentTestModel chan agentTestCall

func (calls agentTestModel) generate(ctx context.Context, req core.Request) (core.Reply, error) {
	call := agentTestCall{ctx, req, make(chan core.Reply, 1)}
	select {
	case calls <- call:
	case <-ctx.Done():
		return core.Reply{}, ctx.Err()
	}
	select {
	case reply := <-call.answer:
		return reply, nil
	case <-ctx.Done():
		return core.Reply{}, ctx.Err()
	}
}

func (calls agentTestModel) next(t *testing.T, ctx context.Context, child bool) agentTestCall {
	t.Helper()
	select {
	case call := <-calls:
		if isChildRequest(call.req) != child {
			t.Fatalf("expected child=%v, got messages %+v", child, call.req.Messages)
		}
		return call
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return agentTestCall{}
	}
}

func openAgentTests(t *testing.T) (context.Context, *Engine, agentTestModel) {
	t.Helper()
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport)})
	return ctx, e, calls
}

func startAgentRun(t *testing.T, ctx context.Context, e *Engine, calls agentTestModel, delegates ...Delegate) (Run, agentTestCall) {
	t.Helper()
	run, err := mustCreate(t, e, SessionConfig{Delegates: delegates}).Send(ctx, "parent request")
	if err != nil {
		t.Fatal(err)
	}
	return run, calls.next(t, ctx, false)
}

func finishAgentRun(t *testing.T, ctx context.Context, e *Engine, calls agentTestModel, run Run, parent agentTestCall, expected, state string) {
	t.Helper()
	parent.answer <- core.Reply{Text: "draft"}
	summary := calls.next(t, ctx, false)
	last := summary.req.Messages[len(summary.req.Messages)-1]
	if !strings.Contains(last.Text, expected) {
		t.Fatalf("missing child outcome %q in %s", expected, last.Text)
	}
	summary.answer <- core.Reply{Text: "summary"}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != state || result.Text != "summary" {
		t.Fatal(result, err)
	}
}

func TestChildReasoningEffort(t *testing.T) {
	for _, tc := range []struct {
		parent string
		levels []string
		want   string
	}{
		{"", []string{"none", "high"}, ""},
		{"xhigh", []string{"high", "xhigh"}, "xhigh"},
		{"max", []string{"medium", "xhigh", "low"}, "xhigh"},
		{"high", []string{"low", "xhigh", "medium"}, "medium"},
		{"medium", []string{"minimal", "low"}, "low"},
		{"low", []string{"minimal"}, "minimal"},
		{"minimal", []string{"none", "low"}, ""},
		{"high", nil, ""},
		{"none", []string{"none", "low"}, "none"},
		{"none", []string{"minimal"}, ""},
		{"Vendor.Fast", []string{"Vendor.Fast", "high"}, "Vendor.Fast"},
		{"Vendor.Fast", []string{"vendor.fast", "high"}, ""},
	} {
		model, err := core.NewModel(core.ModelConfig{Protocol: "openai", RemoteID: "test", ReasoningLevels: tc.levels})
		if err != nil {
			t.Fatal(err)
		}
		if got := childReasoningEffort(model, tc.parent); got != tc.want {
			t.Errorf("parent %q, levels %v: got %q, want %q", tc.parent, tc.levels, got, tc.want)
		}
	}
	if got := childReasoningEffort(core.ModelFunc(nil), "high"); got != "" {
		t.Errorf("model without effort support got %q", got)
	}
}

func TestAgentsInheritDirectParentEffort(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: runEffortModel{calls.generate}, Toolset: toolset.Of(toolset.Delegation), MaxDepth: 2})
	s := mustCreate(t, e, SessionConfig{Scope: "local", ReasoningEffort: "high"})
	run, err := s.Send(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	root := calls.next(t, ctx, false)
	spawn := func(parent, task, want string) (Child, agentTestCall) {
		t.Helper()
		child, err := e.Agents().Spawn(ctx, parent, SpawnOptions{Task: task})
		if err != nil {
			t.Fatal(err)
		}
		call := calls.next(t, ctx, true)
		if got := call.req.ReasoningEffort; got != want {
			t.Fatalf("%s effort = %q, want %q", task, got, want)
		}
		return child, call
	}
	middle, first := spawn(run.TaskID, "middle", "high")
	change := RunModelOptions{RunID: run.ID, ModelID: s.ModelID, ReasoningEffort: "low", Tools: true}
	if _, err := s.SetRunModel(ctx, change, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	leaf, nested := spawn(middle.TaskID, "leaf", "high")
	sibling, later := spawn(run.TaskID, "sibling", "low")
	nested.answer <- core.Reply{Text: "leaf done"}
	later.answer <- core.Reply{Text: "sibling done"}
	if _, err := e.Agents().WaitAll(ctx, []string{leaf.ID, sibling.ID}); err != nil {
		t.Fatal(err)
	}
	first.answer <- core.Reply{Text: "draft"}
	continued := calls.next(t, ctx, true)
	if got := continued.req.ReasoningEffort; got != "high" {
		t.Fatalf("running child changed effort to %q", got)
	}
	continued.answer <- core.Reply{Text: "middle done"}
	if _, err := e.Agents().WaitAll(ctx, []string{middle.ID}); err != nil {
		t.Fatal(err)
	}
	finishAgentRun(t, ctx, e, calls, run, root, "middle done", "Succeeded")
}

func TestAgentsSavedProfileReasoningEffort(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: runEffortModel{calls.generate}, Toolset: toolset.Of(toolset.Delegation), MaxDepth: 2})
	a := e.Agents()
	if _, err := a.SaveProfile(ctx, Profile{Name: "audit", ReasoningEffort: new("bad level")}); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	profile, err := a.SaveProfile(ctx, Profile{Name: "audit", ReasoningEffort: new("medium")})
	if err != nil {
		t.Fatal(err)
	}
	s := mustCreate(t, e, SessionConfig{Scope: "local", ReasoningEffort: "high", Delegates: []Delegate{{ProfileID: profile.ID, When: "Audit changes."}}})
	run, err := s.Send(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	root := calls.next(t, ctx, false)
	middle, err := a.Spawn(ctx, run.TaskID, SpawnOptions{ProfileID: profile.ID, Task: "audit"})
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, true)
	leaf, err := a.Spawn(ctx, middle.TaskID, SpawnOptions{Task: "verify"})
	if err != nil {
		t.Fatal(err)
	}
	nested := calls.next(t, ctx, true)
	if root.req.ReasoningEffort != "high" || first.req.ReasoningEffort != "low" || nested.req.ReasoningEffort != "low" {
		t.Fatalf("root, saved profile and inheriting child efforts = %q, %q, %q", root.req.ReasoningEffort, first.req.ReasoningEffort, nested.req.ReasoningEffort)
	}
	nested.answer <- core.Reply{Text: "verified"}
	if _, err := a.WaitAll(ctx, []string{leaf.ID}); err != nil {
		t.Fatal(err)
	}
	first.answer <- core.Reply{Text: "draft"}
	calls.next(t, ctx, true).answer <- core.Reply{Text: "audit done"}
	if _, err := a.WaitAll(ctx, []string{middle.ID}); err != nil {
		t.Fatal(err)
	}
	finishAgentRun(t, ctx, e, calls, run, root, "audit done", "Succeeded")
}

func TestAgentsProfileScopeAndSubmission(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	a := e.Agents()
	if _, err := a.SaveProfile(ctx, Profile{Name: "default"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := a.SaveProfile(ctx, Profile{Name: "outside", Toolset: toolset.Editor()}); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := a.SaveProfile(ctx, Profile{Name: "missing", Prompt: TemplateRef{ID: "missing", Version: "v1"}}); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	template, err := e.Context().SaveTemplate(ctx, Template{Name: "role", Source: "verify as {{.Role}}"})
	if err != nil {
		t.Fatal(err)
	}
	profile := Profile{Name: "auditor", Prompt: template, Toolset: toolset.None(), Mode: core.ReadOnly, ModelID: "host"}
	saved, err := a.SaveProfile(ctx, profile, Key("save-profile"))
	if err != nil || saved.ID == "" || saved.Version == "" {
		t.Fatal(saved, err)
	}
	if replay, err := a.SaveProfile(ctx, profile, Key("save-profile")); err != nil || replay.ID != saved.ID || replay.Version != saved.Version {
		t.Fatal(replay, err)
	}
	// Publishing a new revision does not silently authorize it for this session.
	run, parent := startAgentRun(t, ctx, e, calls, Delegate{ProfileID: saved.ID, When: "private routing hint"})
	newer, err := a.SaveProfile(ctx, profile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Spawn(ctx, run.TaskID, SpawnOptions{ProfileID: newer.ID, Task: "check"}); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err = a.Spawn(ctx, run.TaskID, SpawnOptions{ProfileID: saved.ID, Task: "check", ModelID: "mock/demo"}); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	in := SpawnOptions{ProfileID: saved.ID, Task: "check", ReturnForm: "report"}
	child, err := a.Spawn(ctx, run.TaskID, in, Key("one-child"))
	if err != nil || child.ProfileVersion != saved.Version || child.ModelID != "host" {
		t.Fatal(child, err)
	}
	call := calls.next(t, ctx, true)
	if replay, err := a.Spawn(ctx, run.TaskID, in, Key("one-child")); err != nil || replay != child {
		t.Fatal(replay, err)
	}
	if _, err = a.Spawn(ctx, child.TaskID, SpawnOptions{Task: "grandchild"}); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	guide := prompt.Result{Instructions: call.req.Instructions}.Text()
	if len(call.req.Tools) != 0 || len(call.req.Messages) != 1 || call.req.Messages[0].Text != "check" || !strings.Contains(guide, "verify as auditor") || strings.Contains(guide, "private routing hint") {
		t.Fatal(call.req)
	}
	artifact, err := e.Publish(ctx, child.TaskID, "finding.txt", []byte("finding"))
	if err != nil {
		t.Fatal(err)
	}
	report := ChildReport{Conclusion: "verified", Evidence: []string{"main.go:12"}, Artifacts: []string{artifact.Ref}, Ran: []string{"go test"}}
	if _, err = a.SubmitResult(ctx, report); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err = a.SubmitResult(call.ctx, ChildReport{}); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	receipt, err := a.SubmitResult(call.ctx, report, Key("report"))
	if err != nil || receipt.ID != child.ID || receipt.State != "Reported" {
		t.Fatal(receipt, err)
	}
	if replay, err := a.SubmitResult(call.ctx, report, Key("report")); err != nil || replay != receipt {
		t.Fatal(replay, err)
	}
	if _, err = a.SubmitResult(call.ctx, report); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	call.answer <- core.Reply{Text: "superseded"}
	outcomes, err := a.WaitAll(ctx, []string{child.ID})
	if err != nil || len(outcomes) != 1 {
		t.Fatal(outcomes, err)
	}
	got := outcomes[0]
	if got.State != "Succeeded" || got.ConfigVersion != saved.Version || got.Report.Conclusion != report.Conclusion || !slices.Equal(got.Report.Artifacts, report.Artifacts) || !slices.Equal(got.Report.Ran, report.Ran) {
		t.Fatal(got)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "verified", "Succeeded")
}

func TestAgentsMessagesCursorAndInterrupt(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, parent := startAgentRun(t, ctx, e, calls)
	a := e.Agents()
	first, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "first"})
	if err != nil {
		t.Fatal(err)
	}
	active := calls.next(t, ctx, true)
	second, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "second"})
	if err != nil {
		t.Fatal(err)
	}
	blocked := calls.next(t, ctx, true)
	if pending, err := a.Result(ctx, first.ID); !errors.Is(err, core.ErrBusy) || pending.State != "Running" {
		t.Fatal(pending, err)
	}
	if _, err = a.Send(ctx, second.ID, "other child's message"); err != nil {
		t.Fatal(err)
	}
	update, err := a.Send(ctx, first.ID, "corrected", Key("correction"))
	if err != nil || update.State != "Accepted" {
		t.Fatal(update, err)
	}
	if replay, err := a.Send(ctx, first.ID, "corrected", Key("correction")); err != nil || replay != update {
		t.Fatal(replay, err)
	}
	watch := ChildWatch{IDs: []string{first.ID}}
	event, err := a.WaitNext(ctx, watch)
	var msg core.Message
	if err != nil || event.Kind != "agent.message" || event.InstanceID != first.ID || decode(event.Data, &msg) != nil || msg.ID != update.ID || msg.Text != "corrected" {
		t.Fatal(event, msg, err)
	}
	watch.After = event.Seq
	task, err := e.Tasks().Get(ctx, first.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tasks().Update(ctx, Progress{TaskID: first.TaskID, Note: "checking"}, Expect(task.Version)); err != nil {
		t.Fatal(err)
	}
	event, err = a.WaitNext(ctx, watch)
	if err != nil || event.Kind != "task.progress" || event.Seq <= watch.After {
		t.Fatal(event, err)
	}
	watch.After = event.Seq
	active.answer <- core.Reply{Text: "before correction"}
	next := calls.next(t, ctx, true)
	if len(next.req.Messages) != 2 || next.req.Messages[1].ID != update.ID || next.req.Messages[1].Text != "corrected" {
		t.Fatal(next.req.Messages)
	}
	stopped, err := a.Interrupt(ctx, second.ID, "superseded", Key("stop"))
	if err != nil || stopped.ID != second.ID || stopped.State != "Cancelled" || !errors.Is(blocked.ctx.Err(), context.Canceled) || next.ctx.Err() != nil {
		t.Fatal(stopped, err)
	}
	if _, err = a.Send(ctx, second.ID, "too late"); err == nil {
		t.Fatal("terminal child accepted a new message")
	}
	next.answer <- core.Reply{Text: `{"summary":"corrected report"}`}
	event, err = a.WaitNext(ctx, watch)
	if err != nil || event.Kind != "agent.finished" || event.InstanceID != first.ID || event.Seq <= watch.After {
		t.Fatal(event, err)
	}
	results, err := a.WaitAll(ctx, []string{second.ID, first.ID})
	if err != nil || len(results) != 2 || results[0].State != "Cancelled" || results[1].State != "Succeeded" || results[1].Report.Conclusion != "corrected report" {
		t.Fatal(results, err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "corrected report", "Partial")
}

func TestAgentsHandoffAcceptance(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, parent := startAgentRun(t, ctx, e, calls)
	a := e.Agents()
	packet, err := e.Publish(ctx, run.TaskID, "handoff.md", []byte("review remaining checks"))
	if err != nil {
		t.Fatal(err)
	}
	target, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "take over"})
	if err != nil {
		t.Fatal(err)
	}
	receiver := calls.next(t, ctx, true)
	sibling, err := a.Spawn(ctx, run.TaskID, SpawnOptions{Task: "separate"})
	if err != nil {
		t.Fatal(err)
	}
	other := calls.next(t, ctx, true)
	task, err := e.Tasks().Get(ctx, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	transfer := Transfer{TaskID: task.ID, TargetID: target.ID, PacketRef: packet.Ref}
	if _, err = a.Handoff(ctx, transfer); !errors.Is(err, core.ErrVersionRequired) {
		t.Fatal(err)
	}
	missing := transfer
	missing.PacketRef = "not-a-packet"
	if _, err = a.Handoff(ctx, missing, Expect(task.Version)); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	proposal, err := a.Handoff(ctx, transfer, Expect(task.Version), Key("handoff"))
	if err != nil || proposal.State != "Pending" || proposal.Version != task.Version {
		t.Fatal(proposal, err)
	}
	if _, err = a.Accept(other.ctx, proposal.ID, Expect(task.Version)); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	before, err := read[taskRow](ctx, e, "tasks", task.ID)
	if err != nil || before.Controller != "" || before.Version != task.Version {
		t.Fatal(before, err)
	}
	initial, err := read[taskRow](ctx, e, "tasks", target.TaskID)
	if err != nil || len(initial.Refs) != 0 || len(initial.Inbox) != 0 {
		t.Fatal(initial, err)
	}
	if _, err := a.Handoff(other.ctx, Transfer{TaskID: sibling.TaskID, TargetID: target.ID, PacketRef: packet.Ref}, Expect(1)); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	accepted, err := a.Accept(receiver.ctx, proposal.ID, Expect(task.Version), Key("accept"))
	if err != nil || accepted.State != "Accepted" || accepted.Version != task.Version+1 {
		t.Fatal(accepted, err)
	}
	if replay, err := a.Accept(receiver.ctx, proposal.ID, Expect(task.Version), Key("accept")); err != nil || replay != accepted {
		t.Fatal(replay, err)
	}
	if _, err = a.Accept(receiver.ctx, proposal.ID, Expect(accepted.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err = a.Handoff(ctx, transfer, Expect(task.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	after, err := read[taskRow](ctx, e, "tasks", task.ID)
	if err != nil || after.Controller != target.ID || after.Version != accepted.Version {
		t.Fatal(after, err)
	}
	dest, err := read[taskRow](ctx, e, "tasks", target.TaskID)
	if err != nil || !slices.Equal(dest.Refs, []string{packet.Ref}) || len(dest.Inbox) != 1 || !slices.Equal(dest.Tools, initial.Tools) || dest.Mode != initial.Mode || dest.ModelID != initial.ModelID {
		t.Fatal(dest, err)
	}
	event, err := a.WaitNext(ctx, ChildWatch{IDs: []string{target.ID}})
	if err != nil || event.Kind != "agent.message" || event.TaskID != target.TaskID {
		t.Fatal(event, err)
	}
	receiver.answer <- core.Reply{Text: "prior draft"}
	updated := calls.next(t, ctx, true)
	if len(updated.req.Messages) != 2 {
		t.Fatal(updated.req.Messages)
	}
	var content map[string]string
	message := updated.req.Messages[1]
	if message.ID != dest.Inbox[0].ID || decode([]byte(message.Text), &content) != nil || content["packet_ref"] != packet.Ref || content["handoff_id"] != proposal.ID || content["source_task_id"] != task.ID {
		t.Fatal(message)
	}
	updated.answer <- core.Reply{Text: `{"summary":"handoff complete"}`}
	other.answer <- core.Reply{Text: `{"summary":"sibling complete"}`}
	if _, err := a.WaitAll(ctx, []string{target.ID, sibling.ID}); err != nil {
		t.Fatal(err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "handoff complete", "Succeeded")
}

func TestAgentsStopBetweenToolCalls(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	tools := core.NewToolRegistry()
	started := make(chan struct{}, 2)
	allow := make(chan struct{})
	def := core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Lookup", Schema: raw(map[string]string{"type": "object"})}
	err := tools.Register(def, func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		select {
		case started <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-allow:
			return raw("found"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation), Tools: tools})
	run, parent := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "lookup twice"})
	if err != nil {
		t.Fatal(err)
	}
	dispatch := calls.next(t, ctx, true)
	dispatch.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("a", "lookup", "{}"), callForTest("b", "lookup", "{}")}}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stopped, err := e.Agents().Interrupt(ctx, child.ID, "stop", Key("explicit-stop"))
	if err != nil || stopped.State != "Cancelled" {
		t.Fatal(stopped, err)
	}
	if replay, err := e.Agents().Interrupt(ctx, child.ID, "stop", Key("explicit-stop")); err != nil || replay != stopped {
		t.Fatal("stop replay", replay, err)
	}
	close(allow)
	if len(started) != 0 || parent.ctx.Err() != nil {
		t.Fatal("unexpected second tool dispatch or cancelled parent")
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "user_stopped", "Partial")
}

func TestAgentStopWaitsOnlyForTargetBranch(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	release := make(chan struct{})
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		reply, err := calls.generate(ctx, req)
		if isChildRequest(req) && countMessagesContaining(req.Messages, "slow branch") != 0 {
			<-release // Hold the stopped worker open until the test verifies all projections.
		}
		return reply, err
	})
	e := mustOpen(t, Config{Model: model, MaxDepth: 2, MaxParallel: 4, Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport)})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	run, main := startAgentRun(t, ctx, e, calls)
	a := e.Agents()
	spawn := func(parent, goal string) (Child, agentTestCall) {
		t.Helper()
		child, err := a.Spawn(ctx, parent, SpawnOptions{Task: goal})
		if err != nil {
			t.Fatal(err)
		}
		return child, calls.next(t, ctx, true)
	}
	target, slow := spawn(run.TaskID, "slow branch")
	other, sibling := spawn(run.TaskID, "unrelated work")
	descendant, nested := spawn(target.TaskID, "inspect")
	old, err := e.Tasks().Get(ctx, target.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := a.Interrupt(ctx, target.ID, "stop branch", Key("stop branch"), Expect(old.Version))
		done <- err
	}()
	for _, request := range []agentTestCall{slow, nested} {
		select {
		case <-request.ctx.Done():
		case err := <-done:
			t.Fatal("stop returned before worker exited", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if main.ctx.Err() != nil || sibling.ctx.Err() != nil {
		t.Fatal("stop crossed branch boundary")
	}
	list, err := a.List(ctx, run.TaskID)
	if err != nil || len(list) != 2 || list[0].ID != target.ID || list[0].State != "CancelRequested" || list[1].ID != other.ID || list[1].State != "Running" {
		t.Fatal("list", list, err)
	}
	if res, err := a.Result(ctx, target.ID); !errors.Is(err, core.ErrBusy) || res.State != "CancelRequested" {
		t.Fatal("result", res, err)
	}
	pending, err := e.Tasks().Get(ctx, target.TaskID)
	if err != nil || pending.State != "CancelRequested" || pending.Version <= old.Version {
		t.Fatal("task", pending, err)
	}
	if _, err := a.Send(ctx, target.ID, "too soon", Expect(pending.Version)); err == nil {
		t.Fatal("accepted input during stop")
	}
	if _, err := a.Interrupt(ctx, target.ID, "second stop", Expect(pending.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("accepted a second stop", err)
	}
	close(release)
	released = true
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for id, reason := range map[string]string{target.ID: "user_stopped", descendant.ID: "parent_stopped"} {
		result, err := a.Result(ctx, id)
		if err != nil || result.State != "Cancelled" || result.Reason != reason {
			t.Fatal(id, result, err)
		}
	}
	if main.ctx.Err() != nil || sibling.ctx.Err() != nil {
		t.Fatal("stopping a child affected other workers")
	}
	st, err := e.Runs().Status(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Cancel(ctx, run.ID, "done", Expect(st.Version)); err != nil {
		t.Fatal(err)
	}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Cancelled" {
		t.Fatal(res, err)
	}
}

func TestAgentModelInterruptDoesNotAuthorizeFollowup(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, main := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true)
	args := raw(map[string]string{"instance_id": child.ID, "reason": "no longer needed"})
	main.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("stop-child", "agent_interrupt", string(args))}}
	next := calls.next(t, ctx, false)
	if res, err := e.Agents().Result(ctx, child.ID); err != nil || res.State != "Cancelled" || res.Reason != "parent_stopped" {
		t.Fatal(res, err)
	}
	row, err := read[childRow](ctx, e, "instances", child.ID)
	if err != nil || row.canContinue() {
		t.Fatal("a parent interrupt granted continuation", row, err)
	}
	next.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Partial" {
		t.Fatal(result, err)
	}
}
