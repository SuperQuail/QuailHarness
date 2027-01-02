package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func ExampleRunTurn() {
	history := []core.Message{{Role: "user", Text: "我叫小青"}, {Role: "assistant", Text: "你好，小青"}}
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		return core.Reply{Text: strings.TrimPrefix(r.Messages[0].Text, "我叫")}, nil
	})
	h := core.History{Messages: history}
	result, err := core.RunTurn(context.Background(), model, h, core.Message{Text: "我叫什么？"})
	if err != nil {
		fmt.Println(err)
		return
	}
	h = result.History
	fmt.Println(len(result.History.Messages), len(h.Messages), h.Messages[3].Text)
	// Output: 4 4 小青
}

func TestHostHistoryIncrementsAndIsolation(t *testing.T) {
	old := []core.Message{{Role: "system", Text: "rules"}, {Role: "user", Text: "first", Parts: []core.Part{{Kind: "text", Text: "first"}}}, {Role: "assistant", Text: "ok"}}
	input := core.Message{Text: "next", Parts: []core.Part{{Kind: "text", Text: "next"}}}
	calls := 0
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		calls++
		if len(r.Messages) != 2+calls*2 || r.Messages[1].Parts[0].Text != "first" {
			t.Fatalf("input: %#v", r.Messages)
		}
		r.Messages[1].Parts[0].Text = "mutated"
		return core.Reply{Text: "answer"}, nil
	})
	h := core.History{Messages: old}
	for range 2 {
		before := h.Clone()
		result, err := core.RunTurn(t.Context(), model, h, input)
		if err != nil || len(result.History.Messages) != len(before.Messages)+2 ||
			result.History.Messages[len(before.Messages)].Role != "user" ||
			result.History.Messages[len(before.Messages)+1].Text != "answer" ||
			len(result.History.Compactions) != len(before.Compactions) {
			t.Fatal(result, err)
		}
		h = result.History
		result.History.Messages[len(result.History.Messages)-2].Parts[0].Text = "bad"
		result.Reply.Parts[0].Text = "bad"
		if before.Messages[1].Parts[0].Text != "first" {
			t.Fatal("aliased append")
		}
		if len(result.Reply.Parts) == 0 || len(result.History.Messages[len(result.History.Messages)-2].Parts) == 0 {
			t.Fatal("missing reply parts")
		}
	}
	if old[1].Parts[0].Text != "first" || input.Parts[0].Text != "next" {
		t.Fatal("input modified")
	}
	window, err := h.Window(1)
	if err != nil || len(window) != 3 || window[0].Role != "system" || window[1].Text != "next" {
		t.Fatal(window, err)
	}
}

func TestHistoryForkAtMessageAndCompaction(t *testing.T) {
	large := strings.Repeat("文", 500)
	h := core.History{Messages: []core.Message{
		{Role: "user", Text: large}, {Role: "assistant", Text: large, Parts: []core.Part{{Kind: "text", Text: large}}},
		{Role: "user", Text: "more"}, {ID: "end", Role: "assistant", Text: "ok"},
	}}
	model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "handoff"}, nil })
	h, err := h.Compact(t.Context(), model, "first")
	if err != nil {
		t.Fatal(err)
	}
	h = h.Append(core.Message{ID: "after", Role: "user", Text: "later"}, core.Message{Role: "assistant", Text: "ok"})
	h, err = h.Compact(t.Context(), model, "second")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		p        core.ForkPoint
		n, marks int
	}{
		{core.ForkPoint{MessageID: "end"}, 4, 0}, {h.Compactions[0].Point, 4, 1}, {core.ForkPoint{MessageID: "after"}, 5, 1}, {h.Compactions[1].Point, 6, 2},
	} {
		b, err := h.Fork(tc.p)
		if err != nil || len(b.Messages) != tc.n || len(b.Compactions) != tc.marks {
			t.Fatal(tc, err)
		}
		view, err := b.Context()
		if err != nil || (tc.marks == 0 && (view[0].Text != large || view[1].Text != large)) || (tc.marks > 0 && (!strings.Contains(view[0].Text, "handoff") || len(view) != tc.n-b.Compactions[tc.marks-1].Through+1)) {
			t.Fatal(err)
		}
		b.Messages[1].Parts[0].Text = "edited"
		if tc.marks > 0 {
			if _, err := b.Context(); !errors.Is(err, core.ErrConflict) {
				t.Fatal(err)
			}
		}
		if h.Messages[1].Parts[0].Text != large {
			t.Fatal("branch changed source")
		}
	}
}

func TestResumeAfterToolReceipt(t *testing.T) {
	ctx := t.Context()
	reg := core.NewToolRegistry()
	ref := core.ToolRef{Name: "echo", Version: "1"}
	calls, tools := 0, 0
	err := reg.Register(core.ToolDef{Ref: ref, Description: "echo", Schema: json.RawMessage(`{"type":"object"}`)}, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		tools++
		return json.RawMessage(`"ok"`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		calls++
		if calls == 1 {
			return core.Reply{Calls: []core.ProposedCall{{CallID: "call", Tool: ref, Args: json.RawMessage("{}")}}}, nil
		}
		if len(req.Messages) != 3 || req.Messages[2].Role != "tool" {
			t.Fatalf("context: %+v", req.Messages)
		}
		return core.Reply{Text: "done"}, nil
	})
	a, err := core.NewAgent(core.AgentConfig{Model: model, Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := core.BeginTurn(core.History{}, core.Message{Text: "start"})
	if err != nil {
		t.Fatal(err)
	}
	var receipt []byte
	var inFlight, final core.Checkpoint
	pause := errors.New("stop after receipt")
	_, err = a.Resume(ctx, cp, func(next core.Checkpoint) error {
		if next.InFlight {
			inFlight = next
		}
		if len(next.Outputs) == 1 {
			receipt, err = json.Marshal(next)
			if err != nil {
				return err
			}
			return pause
		}
		return nil
	})
	if !errors.Is(err, pause) || tools != 1 || calls != 1 {
		t.Fatal(err, tools, calls)
	}
	if _, err = a.Resume(ctx, inFlight, nil); !errors.Is(err, core.ErrUnknown) {
		t.Fatal(err)
	}
	var restored core.Checkpoint
	if err = json.Unmarshal(receipt, &restored); err != nil {
		t.Fatal(err)
	}
	result, err := a.Resume(ctx, restored, func(next core.Checkpoint) error { final = next; return nil })
	if err != nil || result.Reply.Text != "done" || len(result.History.Messages) != 4 || tools != 1 || calls != 2 {
		t.Fatal(result, err, tools, calls)
	}
	if replay, err := a.Resume(ctx, final, nil); err != nil || replay.Reply.Text != "done" || tools != 1 || calls != 2 {
		t.Fatal(replay, err)
	}
	if result.History.Messages[1].Role != "assistant" || result.History.Messages[2].Role != "tool" || result.History.Messages[2].Parts[0].CallID != "call" {
		t.Fatal(result.History.Messages)
	}
}

func TestResumeAfterApprovalBeforeDispatch(t *testing.T) {
	ref := core.ToolRef{Name: "echo", Version: "1"}
	reg := core.NewToolRegistry()
	var calls, executions int
	if err := reg.Register(core.ToolDef{Ref: ref, Description: "echo", Schema: json.RawMessage(`{"type":"object"}`)}, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		executions++
		return json.RawMessage(`"ok"`), nil
	}); err != nil {
		t.Fatal(err)
	}
	verdict := "ask"
	agent, err := core.NewAgent(core.AgentConfig{
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			calls++
			if calls == 1 {
				return core.Reply{Calls: []core.ProposedCall{{CallID: "first", Tool: ref, Args: json.RawMessage("{}")}}}, nil
			}
			return core.Reply{Text: "ok"}, nil
		}),
		Tools: reg,
		Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
			return core.Decision{Verdict: verdict}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := core.BeginTurn(core.History{}, core.Message{Text: "echo"})
	if err != nil {
		t.Fatal(err)
	}
	save := func(next core.Checkpoint) error { cp = next; return nil }
	if _, err = agent.Resume(t.Context(), cp, save); !errors.Is(err, core.ErrApprovalRequired) || cp.InFlight || cp.Pending == nil || executions != 0 {
		t.Fatal(err, cp, executions)
	}
	verdict = "allow"
	// A storage conflict must stop dispatch, not become a tool response.
	if _, err = agent.Resume(t.Context(), cp, func(core.Checkpoint) error { return core.ErrConflict }); !errors.Is(err, core.ErrConflict) || executions != 0 || calls != 1 {
		t.Fatal(err, executions, calls)
	}
	result, err := agent.Resume(t.Context(), cp, save)
	if err != nil || result.Reply.Text != "ok" || executions != 1 || calls != 2 {
		t.Fatal(err, result, executions, calls)
	}
}

func TestRunTurnReturnsFullRawHistory(t *testing.T) {
	ref := core.ToolRef{Name: "echo", Version: "1"}
	reg := core.NewToolRegistry()
	err := reg.Register(core.ToolDef{Ref: ref, Description: "echo", Schema: json.RawMessage(`{"type":"object"}`)}, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"said":"pong"}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		steps++
		switch steps {
		case 1:
			return core.Reply{Calls: []core.ProposedCall{{CallID: "call-1", Tool: ref, Args: json.RawMessage(`{}`)}}}, nil
		case 2:
			if len(req.Messages) != 5 || req.Messages[3].Role != "assistant" || req.Messages[4].Role != "tool" {
				t.Fatalf("tool exchange missing from request: %+v", req.Messages)
			}
			return core.Reply{Text: "final answer"}, nil
		default:
			t.Fatal("unexpected model call")
			return core.Reply{}, nil
		}
	})
	agent, err := core.NewAgent(core.AgentConfig{Model: model, Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	prior := core.History{Messages: []core.Message{{ID: "u0", Role: "user", Text: "hello"}, {ID: "a0", Role: "assistant", Text: "hi"}}}
	result, err := agent.RunTurn(t.Context(), prior, core.Message{Text: "run echo"})
	if err != nil {
		t.Fatal(err)
	}
	h := result.History
	if len(h.Messages) != 6 || len(h.Compactions) != 0 || result.Compaction != nil || len(result.Compactions) != 0 {
		t.Fatal(h, result.Compaction, result.Compactions)
	}
	if h.Messages[2].Role != "user" || h.Messages[2].Text != "run echo" {
		t.Fatal(h.Messages)
	}
	call := h.Messages[3]
	if call.Role != "assistant" || len(call.Parts) != 1 || call.Parts[0].Kind != "tool_call" || call.Parts[0].CallID != "call-1" || call.Parts[0].Tool != ref || call.Parts[0].Text != "{}" {
		t.Fatal(call)
	}
	output := h.Messages[4]
	if output.Role != "tool" || len(output.Parts) != 1 || output.Parts[0].Kind != "tool_result" || output.Parts[0].CallID != "call-1" || output.Parts[0].Text != `{"said":"pong"}` {
		t.Fatal(output)
	}
	if h.Messages[5].Role != "assistant" || h.Messages[5].Text != "final answer" {
		t.Fatal(h.Messages[5])
	}
	if h.Messages[0].Text != "hello" || len(prior.Messages) != 2 {
		t.Fatal("prior raw history was not preserved", h.Messages[:2], prior.Messages)
	}
	view, err := h.Context()
	if err != nil || len(view) != 6 || view[2].Text != "run echo" || view[5].Text != "final answer" {
		t.Fatal(view, err)
	}
}
