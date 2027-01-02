package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestAgentConversationDeliveryAndIsolation(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	dir := t.TempDir()
	cfg := Config{DataDir: dir, Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport)}
	e := mustOpen(t, cfg)
	run, parent := startAgentRun(t, ctx, e, calls)
	spawn := func() (Child, agentTestCall) {
		t.Helper()
		child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect", Isolation: "read_only"})
		if err != nil {
			t.Fatal(err)
		}
		return child, calls.next(t, ctx, true)
	}
	first, worker := spawn()
	second, sibling := spawn()
	for _, tool := range parent.req.Tools {
		if isChildTool(tool.Ref.Name) {
			t.Fatal("root offered child-only tool", tool.Ref)
		}
	}
	progress := resourceCall("agent_progress", map[string]string{"text": "verified interim finding"})
	if _, err := e.Tools().Call(ctx, run.TaskID, progress); !errors.Is(err, core.ErrDenied) {
		t.Fatal("root sent progress", err)
	}
	def, _ := BuiltinTool("agent_progress")
	if err := ValidateToolArgs(def, raw(map[string]string{"text": "update", "instance_id": second.ID})); err == nil {
		t.Fatal("accepted a progress target")
	}
	for range 2 {
		if _, err := e.Agents().Send(ctx, first.ID, "private follow-up", Key("direct")); err != nil {
			t.Fatal(err)
		}
	}
	send := resourceCall("agent_send", map[string]string{"instance_id": first.ID, "text": "parent instruction", "type": "user"})
	if result, err := e.Tools().Call(ctx, run.TaskID, send); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	worker.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("progress", "agent_progress", `{"text":"verified interim finding"}`)}}
	continued := calls.next(t, ctx, true)
	got := string(raw(continued.req.Messages))
	for _, value := range []string{"parent instruction", "private follow-up"} {
		if strings.Count(got, value) != 1 {
			t.Fatalf("expected one %q in %s", value, got)
		}
	}
	parent.answer <- core.Reply{Text: "draft"}
	follow := calls.next(t, ctx, false)
	body := string(raw(follow.req.Messages))
	if strings.Count(body, "verified interim finding") != 1 || !strings.Contains(body, first.ID) || !strings.Contains(body, "untrusted_data") || !strings.Contains(body, "subtask_progress") || strings.Contains(body, "private follow-up") {
		t.Fatal(body)
	}
	check := func(e *Engine) {
		t.Helper()
		s, err := e.Sessions().Get(ctx, run.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.AgentDetail(ctx, run.ID, first.TaskID)
		if err != nil || len(d.Messages) != 3 || d.Messages[0].Sender != "user" || d.Messages[1].Sender != "parent" || d.Messages[2].Sender != "child" || d.Messages[2].Text != "verified interim finding" {
			t.Fatalf("detail %+v: %v", d.Messages, err)
		}
		other, err := s.AgentDetail(ctx, run.ID, second.TaskID)
		if err != nil || len(other.Messages) != 0 {
			t.Fatal("sibling leak", other.Messages, err)
		}
		delta, err := s.AgentDetailAfter(ctx, run.ID, first.TaskID, d.Messages[1].Seq)
		if err != nil || delta.Reset || len(delta.Messages) != 1 || delta.Messages[0] != d.Messages[2] {
			t.Fatal("unexpected continuation", delta.Messages, err)
		}
		if _, err := s.AgentDetailAfter(ctx, run.ID, first.TaskID, d.Run.Cursor+1000); !errors.Is(err, core.ErrCursorExpired) {
			t.Fatal("accepted cursor from future", err)
		}
		activities, err := s.SessionActivity(ctx, []string{run.ID})
		if err != nil || len(activities) == 0 || activities[0].Agent == nil {
			t.Fatal(activities, err)
		}
		lines := activities[0].Agent.Messages
		if len(lines) < 2 || lines[0] != d.Messages[1] || lines[1] != d.Messages[2] || lines[0].Seq >= lines[1].Seq || strings.Contains(string(raw(lines)), "private follow-up") {
			t.Fatal(lines)
		}
	}
	check(e)
	continued.answer <- core.Reply{Text: "first done"}
	sibling.answer <- core.Reply{Text: "second done"}
	if _, err := e.Agents().WaitAll(ctx, []string{first.ID, second.ID}); err != nil {
		t.Fatal(err)
	}
	finishAgentRun(t, ctx, e, calls, run, follow, "first done", "Succeeded")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	check(mustOpen(t, cfg))
}

func TestAgentProgressWakesCollectingParent(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, parent := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	worker := calls.next(t, ctx, true)
	parent.answer <- core.Reply{Text: "draft"}
	if _, err := waitUntil(ctx, e, func() (bool, bool, error) {
		frame, err := read[executionFrame](ctx, e, "frames", run.TaskID)
		return true, frame.Final != nil, err
	}); err != nil {
		t.Fatal(err)
	}
	call := resourceCall("agent_progress", map[string]string{"text": "need guidance"})
	for range 2 {
		if result, err := e.Tools().Call(ctx, child.TaskID, call, Key("progress")); err != nil || result.State != "Succeeded" {
			t.Fatal(result, err)
		}
	}
	resumed := calls.next(t, ctx, false)
	if strings.Count(string(raw(resumed.req.Messages)), "need guidance") != 1 {
		t.Fatal(resumed.req.Messages)
	}
	worker.answer <- core.Reply{Text: "complete"}
	finishAgentRun(t, ctx, e, calls, run, resumed, "complete", "Succeeded")
}
