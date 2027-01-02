package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func TestAgentReasoningWatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	h, e, workspace, next := subagentHost(t, ctx)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: workspace})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Send(ctx, "parent")
	if err != nil {
		t.Fatal(err)
	}
	parent := next()
	spawn := func(goal string) (app.Child, subagentCall) {
		t.Helper()
		child, err := e.Agents().Spawn(ctx, run.TaskID, app.SpawnOptions{Task: goal, Isolation: "read_only"})
		if err != nil {
			t.Fatal(err)
		}
		return child, next()
	}
	child, worker := spawn("inspect")
	sibling, other := spawn("review")
	manual, err := e.Tasks().Create(ctx, app.TaskSpec{ParentID: child.TaskID, Goal: "progress only"})
	if err != nil {
		t.Fatal(err)
	}
	q := request{Op: "watchAgent", WorkspaceID: workspace, SessionID: s.ID, RunID: run.ID, TaskID: child.TaskID}
	initial, err := s.AgentDetail(ctx, run.ID, child.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	q.After = initial.Run.Cursor
	for _, change := range []func(*request){
		func(b *request) { b.TaskID = "" },
		func(b *request) { b.TaskID = run.TaskID },
		func(b *request) { b.TaskID = manual.ID },
		func(b *request) { b.SessionID = "another" },
		func(b *request) { b.After++ },
	} {
		bad := q
		change(&bad)
		if _, err := h.call(ctx, bad, func(object) error { t.Fatal("unbound stream delivered data"); return nil }); err == nil || ctx.Err() != nil {
			t.Fatal("invalid watch was not rejected", bad, err)
		}
	}
	parent.delta(t, core.Delta{Kind: "reasoning_summary", Text: "parent only"})
	other.delta(t, core.Delta{Kind: "reasoning_summary", Text: "sibling only"})
	worker.delta(t, core.Delta{Kind: "text", Text: "private worker draft"})
	worker.delta(t, core.Delta{Kind: "tool_args", Text: "sensitive args"})
	worker.delta(t, core.Delta{Kind: "reasoning_summary", ReasoningKind: "thinking", Text: "first"})

	stop := errors.New("end test watch")
	var turn string
	var previews []string
	var committed int64
	_, err = h.call(ctx, q, func(ev object) error {
		if ev["taskID"] != child.TaskID || ev["runID"] != run.ID || ev["instanceID"] != nil {
			t.Fatal("wrong binding", ev)
		}
		switch ev["kind"] {
		case "model.reasoning.preview":
			if !ev["persistent"].(bool) && ev["seq"] == q.After && ev["turnID"] != "" {
				if turn != "" && turn != ev["turnID"] {
					t.Fatal("turn changed during preview", ev)
				}
				turn = ev["turnID"].(string)
			} else {
				t.Fatal("invalid preview cursor or turn", ev)
			}
			b, _ := json.Marshal(ev["data"])
			var data map[string]string
			if json.Unmarshal(b, &data) != nil || len(data) != 2 || data["reasoningKind"] != "thinking" {
				t.Fatal("unexpected reasoning projection", string(b))
			}
			previews = append(previews, data["text"])
			if len(previews) == 1 {
				worker.delta(t, core.Delta{Kind: "reasoning_summary", ReasoningKind: "thinking", Text: " second"})
			} else {
				worker.answer <- "review complete"
			}
		case "model.reasoning":
			if ev["turnID"] != turn || ev["data"] != nil || ev["persistent"] != true {
				t.Fatal("unexpected durable signal", ev)
			}
			committed = ev["seq"].(int64)
		case "model.completed":
			if ev["turnID"] != turn || ev["data"] != nil || ev["seq"].(int64) <= committed {
				t.Fatal("wrong completion", ev)
			}
			return stop
		default:
			t.Fatal("non-reasoning content on child stream", ev)
		}
		return nil
	})
	if !errors.Is(err, stop) || len(previews) != 2 || previews[0] != "first" || previews[1] != "first second" || committed <= q.After {
		t.Fatal(previews, committed, err)
	}
	if _, err := e.Agents().WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	// The main watch advances across the child's saved event without the
	// preview or its text, even while another child is actively thinking.
	root := q
	root.Op, root.TaskID = "watch", ""
	_, err = h.call(ctx, root, func(ev object) error {
		if ev["taskID"] != run.TaskID && (ev["data"] != nil || ev["persistent"] != true) {
			t.Fatal("child leaked into main stream", ev)
		}
		if ev["seq"] == committed && ev["kind"] == "model.reasoning" {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatal("missing main cursor", err)
	}
	q.Op = "agentDetail"
	detail, err := h.call(ctx, q, nil)
	if err != nil || detail["instanceID"] != nil {
		t.Fatal(detail, err)
	}
	lines := detail["messages"].([]object)
	if len(lines) != 1 || lines[0]["turnID"] != turn || lines[0]["seq"] != committed ||
		lines[0]["sender"] != "summary" || lines[0]["text"] != "first second" || lines[0]["reasoningKind"] != "thinking" {
		t.Fatal("saved preview missing or duplicated", lines)
	}
	q.After = committed
	if delta, err := h.call(ctx, q, nil); err != nil || len(delta["messages"].([]object)) != 0 {
		t.Fatal("reasoning repeated on cursor resume", delta, err)
	}
	q.TaskID, q.After = sibling.TaskID, 0
	if peer, err := h.call(ctx, q, nil); err != nil || len(peer["messages"].([]object)) != 0 {
		t.Fatal("reasoning appeared in sibling", peer, err)
	}
	q.Op, q.TaskID = "messages", ""
	main, err := h.call(ctx, q, nil)
	data, _ := json.Marshal(main)
	if err != nil || strings.Contains(string(data), "first second") || strings.Contains(string(data), "sibling only") {
		t.Fatal("child reasoning leaked into main history", err)
	}
}
