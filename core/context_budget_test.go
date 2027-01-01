package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type dispatchBudgetModel struct {
	ModelFunc
	window, output int
}

func (m dispatchBudgetModel) ContextWindow() int     { return m.window }
func (m dispatchBudgetModel) MaxOutputTokens() int   { return m.output }
func (dispatchBudgetModel) ProtocolIdentity() string { return "budget-model" }

func TestDispatchBudgetResumeAndRawHistory(t *testing.T) {
	const window, output, measured = 2000, 600, 1300
	body := raw(strings.Repeat("界", 20_000))
	tools := NewToolRegistry()
	def := ToolDef{Ref: ToolRef{Name: "lookup", Version: "1"}, Description: "Lookup", Schema: raw(map[string]string{"type": "object"})}
	runs, calls := 0, 0
	if err := tools.Register(def, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		runs++
		return body, nil
	}); err != nil {
		t.Fatal(err)
	}
	var firstSize int
	model := dispatchBudgetModel{window: window, output: output, ModelFunc: func(_ context.Context, req Request) (Reply, error) {
		calls++
		if calls == 1 {
			firstSize = EstimateContextTokens(req)
			actual := int64(measured)
			reply := Reply{Calls: []ProposedCall{{CallID: "look", Tool: def.Ref, Args: json.RawMessage(`{}`)}}, Usage: Usage{InputTokens: &actual}}
			return reply.WithResponseReasoning(req, "budget-model", []ResponseReasoning{{ID: "item", EncryptedContent: "opaque"}}), nil
		}
		if calls == 2 {
			if n := measured + EstimateContextTokens(req) - firstSize; n > window-output || n <= measured {
				t.Fatalf("calibrated continuation size = %d", n)
			}
			if items := req.ResponseReasoning("budget-model", 1); len(items) != 1 || items[0].EncryptedContent != "opaque" {
				t.Fatal("lost protocol continuation on restart")
			}
		}
		if req.Messages[0].Text != "ask" || !closedToolBatch(req.Messages[1], req.Messages[2:3]) {
			t.Fatal("lost original user message or tool pair")
		}
		m := req.Messages[2]
		if m.Text != m.Parts[0].Text || !json.Valid([]byte(m.Text)) || textTokens(m.Text) > window/10 || !strings.Contains(m.Text, `"truncated":true`) {
			t.Fatalf("unbounded or invalid result at dispatch %d: %d tokens", calls, textTokens(m.Text))
		}
		return Reply{Text: "done"}, nil
	}}
	newAgent := func(limit int) *Agent {
		t.Helper()
		a, err := NewAgent(AgentConfig{Model: model, Tools: tools, ContextWindow: limit})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := newAgent(window * 2)
	cp, err := BeginTurn(History{}, Message{Text: "ask"})
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("receipt saved")
	_, err = a.Resume(t.Context(), cp, func(saved Checkpoint) error {
		if len(saved.Outputs) != 0 {
			cp = saved
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || cp.InFlight || len(cp.Outputs) != 1 || string(cp.Outputs[0].Data) != string(body) {
		t.Fatalf("missing original receipt on pause: %v", err)
	}
	if _, err = newAgent(40).Resume(t.Context(), cp, nil); !errors.Is(err, ErrLimit) || runs != 1 || calls != 1 {
		t.Fatalf("tiny window replayed the receipt or dispatched: %v runs=%d calls=%d", err, runs, calls)
	}
	var settled Checkpoint
	result, err := a.Resume(t.Context(), cp, func(saved Checkpoint) error { settled = saved; return nil })
	if err != nil || runs != 1 || calls != 2 || result.Reply.Text != "done" {
		t.Fatalf("resume: %v runs=%d calls=%d", err, runs, calls)
	}
	if _, err = newAgent(40).Resume(t.Context(), settled, nil); err != nil || calls != 2 {
		t.Fatalf("final receipt needs no context: %v", err)
	}
	if _, err = a.RunTurn(t.Context(), result.History, Message{Text: "again"}); err != nil || calls != 3 || runs != 1 {
		t.Fatalf("raw history replay: %v calls=%d runs=%d", err, calls, runs)
	}
	settled.Messages[2].Parts[0].Text = "changed"
	for _, history := range []History{result.History, settled.History} {
		if len(history.Messages) != 4 || history.Messages[2].Text != string(body) || history.Messages[2].Parts[0].Text != string(body) {
			t.Fatal("preview mutated raw history")
		}
	}
}

func TestDispatchBudgetCompactionRebuild(t *testing.T) {
	const window = 4096
	body := string(raw(strings.Repeat("原", 32_000)))
	h := History{Messages: []Message{
		{Role: "user", Text: "first"}, {Role: "assistant", Text: strings.Repeat("旧", 3600)},
		{Role: "user", Text: "recent"}, {Role: "assistant", Parts: []Part{{Kind: "tool_call", CallID: "r", Text: "{}"}}},
		{Role: "tool", Text: body, Parts: []Part{{Kind: "tool_result", CallID: "r", Text: body}}}, {Role: "assistant", Text: "ok"},
	}}
	answers := 0
	model := dispatchBudgetModel{window: window, ModelFunc: func(_ context.Context, req Request) (Reply, error) {
		if EstimateContextTokens(req) > window {
			t.Fatal("over-limit dispatch")
		}
		if len(req.Instructions) > 0 {
			if strings.Contains(req.Messages[0].Text, "recent") {
				t.Fatal("raw tool size displaced the bounded recent turn")
			}
			return Reply{Text: "handoff"}, nil
		}
		answers++
		if len(req.Messages) != 6 || req.Messages[1].Text != "recent" || req.Messages[5].Text != "current" ||
			!closedToolBatch(req.Messages[2], req.Messages[3:4]) || textTokens(req.Messages[3].Text) > window/10 {
			t.Fatal("wrong projection after installing a compaction")
		}
		return Reply{Text: "done"}, nil
	}}
	out, err := RunTurn(t.Context(), model, h, Message{Text: "current"})
	if err != nil || answers != 1 || out.Compaction == nil || out.Compaction.Through != 2 || out.History.Messages[4].Parts[0].Text != body || h.Messages[4].Parts[0].Text != body {
		t.Fatalf("rebuild: %v answers=%d mark=%+v", err, answers, out.Compaction)
	}
	if _, err := out.History.Context(); err != nil {
		t.Fatalf("mark no longer authenticates raw history: %v", err)
	}
}

func TestDispatchBudgetAnchorPressure(t *testing.T) {
	const window = 20_000
	body := string(raw(strings.Repeat("文", 1500)))
	exchange := func(id, text string) []Message {
		return []Message{
			{Role: "assistant", Parts: []Part{{Kind: "tool_call", CallID: id, Text: `{}`}}},
			{Role: "tool", Text: text, Parts: []Part{{Kind: "tool_result", CallID: id, Text: text}}},
		}
	}
	input := []Message{{Role: "user", Text: "keep"}}
	prefix := append(input, exchange("one", body)...)
	messages := append(prefix, exchange("two", `"latest"`)...)
	anchor := &ContextAnchor{Estimate: EstimateContextTokens(Request{Messages: prefix}), Actual: 16_100}
	model := dispatchBudgetModel{window: window, output: 4000}
	req := Request{Messages: messages}
	b, err := FitContext(&req, model, window, anchor, nil)
	if err != nil || b.Calibrated || b.Soft != 16_000 || b.Hard != 16_000 || b.Tokens != EstimateContextTokens(req) || b.Tokens >= anchor.Estimate ||
		req.Messages[2].Text == body || messages[2].Parts[0].Text != body || req.Messages[4].Text != `"latest"` || req.Messages[0].Text != "keep" {
		t.Fatalf("calibrated pressure did not refit the edited view: %+v %v", b, err)
	}
	short := Request{Messages: input}
	b, err = FitContext(&short, model, window, anchor, nil)
	if err != nil || b.Calibrated || b.Tokens != EstimateContextTokens(short) {
		t.Fatalf("shorter request reused a stale measurement: %+v %v", b, err)
	}
	// Equal counts cannot identify whether the anchor, bound or local estimate won.
	anchor.Actual = anchor.Estimate
	req = Request{Messages: messages}
	b, err = FitContext(&req, model, window, anchor, nil)
	if err != nil || !b.Calibrated || b.Estimate != b.Tokens {
		t.Fatalf("matching anchor: %+v %v", b, err)
	}
	bound := b.Estimate
	b, err = FitContext(&req, model, window, anchor, func(*Request) (*int, error) { return &bound, nil })
	if err != nil || b.Calibrated || b.Tokens != bound {
		t.Fatalf("bound took precedence: %+v %v", b, err)
	}
	anchor.Actual = 15_000
	req = Request{Messages: messages}
	b, err = FitContext(&req, model, window, anchor, nil)
	if err != nil || b.Tokens < 15_000 || b.Tokens >= b.Soft || req.Messages[2].Text != body {
		t.Fatalf("ordinary request changed below the threshold: %+v %v", b, err)
	}
}
