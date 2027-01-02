package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core/prompt"
)

func stageExchange(id string, bodies ...string) []Message {
	ref := ToolRef{Name: "lookup", Version: "1"}
	out := []Message{{Role: "assistant"}}
	for i, body := range bodies {
		callID := fmt.Sprintf("%s-%d", id, i)
		out[0].Parts = append(out[0].Parts, Part{Kind: "tool_call", Tool: ref, CallID: callID, Text: `{}`})
		out = append(out, Message{Role: "tool", Text: body, Parts: []Part{{Kind: "tool_result", CallID: callID, Tool: ref, Text: body}}})
	}
	return out
}

func stageTools(t *testing.T, count *int, body string) *ToolRegistry {
	t.Helper()
	reg := NewToolRegistry()
	err := reg.Register(ToolDef{Ref: ToolRef{Name: "lookup", Version: "1"}, Description: "Lookup", Schema: json.RawMessage(`{"type":"object"}`)}, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		*count++
		return json.RawMessage(body), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestTurnStageFirstTaskPressureAndStablePrefix(t *testing.T) {
	const window, calls = 16000, 12
	body := string(raw(strings.Repeat("文", 1080)))
	input := strings.Repeat("问", 770)
	var executions, summaries, answers int
	var previous Request
	tools := stageTools(t, &executions, body)
	model := ModelFunc(func(_ context.Context, r Request) (Reply, error) {
		if len(r.Instructions) > 0 && r.Instructions[0].ID == "core.compaction" {
			summaries++
			if len(r.Tools) != 0 || strings.Contains(r.Messages[0].Text, input) || !strings.Contains(r.Messages[0].Text, "step-0") || strings.Contains(r.Messages[0].Text, "step-11") {
				t.Fatal("handoff did not isolate older exchanges")
			}
			return Reply{Text: "stage evidence step-0"}, nil
		}
		if r.Messages[0].Text != input || len(r.Tools) != 1 || len(r.Instructions) != 1 || r.Instructions[0].Content != "keep policy" {
			t.Fatal("lost input, policy or tool definition")
		}
		if answers < calls {
			if summaries != 0 || len(r.Messages) != 1+answers*2 || answers > 0 && !reflect.DeepEqual(r.Messages[:len(previous.Messages)], previous.Messages) {
				t.Fatal("rewrote a low-pressure prefix", answers)
			}
			previous = r
			id := fmt.Sprintf("step-%d", answers)
			answers++
			return Reply{Calls: []ProposedCall{{CallID: id, Tool: r.Tools[0].Ref, Args: json.RawMessage(`{}`)}}}, nil
		}
		full := previous
		last := r.Messages[len(r.Messages)-2:]
		full.Messages = append(cloneMessages(previous.Messages), last...)
		fit := full
		b, err := FitContext(&fit, nil, window, nil, nil)
		after := EstimateContextTokens(r)
		if err != nil || b.Before < b.Soft || b.Tokens >= b.Soft || b.Tokens <= b.Target || b.Target != 10000 || after < window*60/100 || after > window*65/100 {
			t.Fatalf("before/trim/after: %+v -> %d (%v)", b, after, err)
		}
		if summaries != 1 || !strings.Contains(r.Messages[1].Text, "stage evidence") || last[1].Text != body || last[1].Parts[0].CallID != "step-11" {
			t.Fatal("wrong handoff or latest batch")
		}
		t.Logf("actual full request: %d -> fallback trim %d -> dispatch %d/%d (%.2f%%)", b.Before, b.Tokens, after, window, 100*float64(after)/window)
		return Reply{Text: "finished"}, nil
	})
	a, err := NewAgent(AgentConfig{Model: model, Tools: tools, Prompt: prompt.New().Role("keep policy"), ContextWindow: window})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.RunTurn(t.Context(), History{}, Message{Text: input})
	if err != nil || result.Reply.Text != "finished" || result.TurnCompactions != 1 || executions != calls || len(result.History.Messages) != calls*2+2 || len(result.History.Compactions) != 0 || result.Compaction != nil || len(result.SummaryUsage) != 1 {
		t.Fatalf("result: err=%v runs=%d stages=%d raw=%d", err, executions, result.TurnCompactions, len(result.History.Messages))
	}
	for i := range calls {
		if m := result.History.Messages[2*i+2]; m.Text != body || m.Parts[0].Text != body {
			t.Fatal("lost original receipt", i)
		}
	}
}

func TestTurnStageDeepSeekOverflowRestart(t *testing.T) {
	const window = 4096
	var requests, summaries, executions int
	var before []json.RawMessage
	body := string(raw(map[string]any{"truncated": true, "result_id": "receipt-1", "head": strings.Repeat("初", 245)}))
	tools := stageTools(t, &executions, body)
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var in struct {
			Messages []json.RawMessage `json:"messages"`
			Tools    []json.RawMessage `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Fatal(err)
		}
		status := http.StatusOK
		var response string
		if len(in.Tools) == 0 {
			summaries++
			if strings.Contains(string(raw(in.Messages)), "PRIVATE_THINKING") || !strings.Contains(string(raw(in.Messages)), "receipt-1") {
				t.Fatal("leaked private thinking or lost evidence")
			}
			response = `{"choices":[{"message":{"content":"earlier finding"},"finish_reason":"stop"}]}`
		} else {
			requests++
			switch requests {
			case 1, 2:
				response = fmt.Sprintf(`{"choices":[{"message":{"content":"step %d","reasoning_content":"PRIVATE_THINKING_%d","tool_calls":[{"id":"c%d","type":"function","function":{"name":"lookup","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, requests, requests, requests)
			case 3:
				before = in.Messages
				status = http.StatusBadRequest
				response = `{"error":{"code":"context_length_exceeded","message":"too long"}}`
			case 4:
				if len(before) != 5 || len(in.Messages) != len(before) {
					t.Fatal("changed signed positions")
				}
				for i, msg := range in.Messages {
					if i != 2 && string(msg) != string(before[i]) {
						t.Fatal("changed protected message", i)
					}
				}
				if !strings.Contains(string(in.Messages[1]), "PRIVATE_THINKING_1") || !strings.Contains(string(in.Messages[3]), "PRIVATE_THINKING_2") || !strings.Contains(string(in.Messages[2]), "earlier finding") || !strings.Contains(string(in.Messages[2]), "receipt-1") || !strings.Contains(string(in.Messages[2]), `"tool_call_id":"c1"`) {
					t.Fatal("missing continuation data, original ID or handoff")
				}
				response = `{"choices":[{"message":{"content":"done"},"finish_reason":"stop"}]}`
			default:
				t.Fatal("unexpected retry")
			}
		}
		return &http.Response{Request: r, Header: make(http.Header), StatusCode: status, Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	open := func() *Agent {
		m, err := NewModel(ModelConfig{Protocol: "openai-compatible", RemoteID: "deepseek", ContextWindow: window, Endpoint: "https://offline.invalid/v1", HTTPClient: &http.Client{Transport: transport}})
		if err != nil {
			t.Fatal(err)
		}
		a, err := NewAgent(AgentConfig{Model: m, Tools: tools})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	cp, err := BeginTurn(History{}, Message{Text: "first task"})
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("restart after installed handoff")
	_, err = open().Resume(t.Context(), cp, func(saved Checkpoint) error {
		if !saved.InFlight && saved.OverflowRetry && saved.TurnCompactions == 1 {
			cp = saved
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || cp.Protocol == nil || cp.TurnPlan != nil || cp.OverflowRecoveries != 1 || summaries != 1 {
		t.Fatalf("before restart: %v proposals=%d summaries=%d", err, requests, summaries)
	}
	view := Request{Messages: cp.Messages}.WithProtocol(cp.Protocol)
	b, err := FitContext(&view, open().cfg.Model, window, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = PlanTurnCompaction(view, 0, window, b, true); !errors.Is(err, ErrNotFound) {
		t.Fatal("same old batch could be summarized twice", err)
	}
	result, err := open().Resume(t.Context(), cp, nil)
	if err != nil || result.Reply.Text != "done" || executions != 2 || requests != 4 || summaries != 1 || result.History.Messages[2].Text != body || len(result.History.Compactions) != 0 {
		t.Fatalf("restart: %v requests=%d summaries=%d tools=%d", err, requests, summaries, executions)
	}
	t.Logf("DeepSeek simulated wire: %d messages, %d model requests including overflow/retry, %d summary, %d executions", len(before), requests, summaries, executions)
}

func TestTurnStageChunkRecovery(t *testing.T) {
	const window = 8000
	var summaries, answers int
	model := ModelFunc(func(_ context.Context, r Request) (Reply, error) {
		if len(r.Instructions) > 0 {
			summaries++
			if EstimateContextTokens(r) > window || summaries > 1 && !strings.Contains(r.Messages[0].Text, "progress-1") {
				t.Fatal("lost previous chunk or oversize summary request")
			}
			return Reply{Text: fmt.Sprintf("progress-%d", summaries)}, nil
		}
		answers++
		if len(r.Messages) != 4 || r.Messages[0].Text != "goal" || !strings.Contains(r.Messages[1].Text, "progress-2") || r.Messages[3].Parts[0].CallID != "7-0" {
			t.Fatal("wrong resumed dispatch view")
		}
		return Reply{Text: "done"}, nil
	})
	agent, err := NewAgent(AgentConfig{Model: model, ContextWindow: window})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := BeginTurn(History{}, Message{Text: "goal"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		cp.Messages = append(cp.Messages, stageExchange(fmt.Sprint(i), string(raw(strings.Repeat("甲", 760))))...)
	}
	cp.History.Messages = cloneMessages(cp.Messages)
	cp.ContextAnchor = &ContextAnchor{Key: contextModelKey(model), Actual: 14000, Estimate: EstimateContextTokens(Request{Messages: cp.Messages})}
	stop := errors.New("restart")
	for i := range 3 {
		_, err = agent.Resume(t.Context(), cp, func(next Checkpoint) error {
			if next.InFlight {
				return nil
			}
			if i == 0 && next.TurnPlan != nil && !next.TurnPlan.Summary.Done() || i == 1 && next.TurnPlan != nil && next.TurnPlan.Summary.Done() || i == 2 && next.TurnCompactions == 1 {
				cp = next
				return stop
			}
			return nil
		})
		if !errors.Is(err, stop) || answers != 0 || summaries != min(2, i+1) || cp.SummaryPlan != nil || len(cp.History.Messages) != 17 {
			t.Fatalf("checkpoint %d: %v summaries=%d answers=%d", i, err, summaries, answers)
		}
	}
	result, err := agent.Resume(t.Context(), cp, nil)
	if err != nil || summaries != 2 || answers != 1 || len(result.SummaryUsage) != 2 || result.TurnCompactions != 1 || len(result.History.Messages) != 18 {
		t.Fatalf("resume: %v summaries=%d answers=%d", err, summaries, answers)
	}
}

func TestTurnCompactionToolOnlyHandoff(t *testing.T) {
	const window = 4096
	body := string(raw(strings.Repeat("result 🦆\n", 1300)))
	messages := []Message{{Role: "user", Text: "keep the latest exchange"}}
	messages = append(messages, stageExchange("old", body)...)
	messages = append(messages, stageExchange("new", `true`)...)
	plan, err := PlanTurnCompaction(Request{Messages: messages}, 0, window, ContextBudget{Hard: window}, true)
	if err != nil || len(plan.Summary.Chunks) < 2 {
		t.Fatal("expected a multi-chunk tool handoff", err)
	}
	var p CompactionPlan
	if err := json.Unmarshal(raw(plan.Summary), &p); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	for !p.Done() {
		prompt := p.Request().Instructions[0].Content
		if !strings.Contains(prompt, "completed tool calls") || strings.Contains(prompt, "user's language") ||
			strings.Contains(prompt, "Merge the previous handoff") != (p.Mark.Summary != "") {
			t.Fatalf("incorrect tool-only directive after checkpoint: %s", prompt)
		}
		for _, line := range strings.Split(strings.TrimSuffix(p.Chunks[0], "\n"), "\n") {
			var record summaryRecord
			if err := json.Unmarshal([]byte(line), &record); err != nil || record.Ref != "old-0" {
				t.Fatal("invalid tool record", err)
			}
			for _, result := range record.ToolResults {
				if result.CallID != "old-0" || result.Name != "lookup" {
					t.Fatal("incomplete result identity")
				}
				output.WriteString(result.Text)
			}
		}
		if err := p.Accept(Reply{Text: "evidence"}); err != nil {
			t.Fatal(err)
		}
	}
	if output.String() != body {
		t.Fatal("tool result did not survive fragmentation")
	}
}

func TestTurnStageFailureAndHardLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   Reply
		failure error
		over    bool
	}{
		{"timeout", Reply{}, context.DeadlineExceeded, false},
		{"interrupted", Reply{Text: "handoff", StopReason: "length"}, nil, false},
		{"no-shrink", Reply{Text: strings.Repeat("大", 155)}, nil, false},
		{"oversized", Reply{Text: strings.Repeat("大", 900)}, nil, false},
		{"hard", Reply{}, ErrContextOverflow, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp, err := BeginTurn(History{}, Message{Text: "must keep"})
			if err != nil {
				t.Fatal(err)
			}
			for i := range 2 {
				cp.Messages = append(cp.Messages, stageExchange(fmt.Sprint(i), string(raw(strings.Repeat("甲", 110))))...)
			}
			cp.History.Messages = cloneMessages(cp.Messages)
			var summaries, answers int
			model := dispatchBudgetModel{window: 4096, output: 512, ModelFunc: func(_ context.Context, r Request) (Reply, error) {
				if len(r.Instructions) > 0 {
					summaries++
					return tc.reply, tc.failure
				}
				answers++
				if !reflect.DeepEqual(r.Messages, cp.Messages) {
					t.Fatal("failed candidate replaced the original view")
				}
				return Reply{Text: "ok"}, nil
			}}
			agent, err := NewAgent(AgentConfig{Model: model})
			if err != nil {
				t.Fatal(err)
			}
			cp.ContextAnchor = &ContextAnchor{Key: contextModelKey(model), Estimate: EstimateContextTokens(Request{Messages: cp.Messages}), Actual: 3500}
			if tc.over {
				cp.ContextAnchor.Actual = 3900
			}
			var saved Checkpoint
			stop := errors.New("after skip")
			_, err = agent.Resume(t.Context(), cp, func(next Checkpoint) error {
				if next.SummarySkipped && !next.InFlight {
					saved = next
					return stop
				}
				return nil
			})
			if !errors.Is(err, stop) || summaries != 1 || saved.TurnPlan != nil || saved.TurnCompactions != 0 || saved.CompactionRearmAt != cp.ContextAnchor.Actual+2048 || !reflect.DeepEqual(saved.Messages, cp.Messages) {
				t.Fatalf("skip: %v summaries=%d rearm=%d", err, summaries, saved.CompactionRearmAt)
			}
			_, err = agent.Resume(t.Context(), saved, nil)
			if summaries != 1 || tc.over && (!errors.Is(err, ErrLimit) || answers != 0) || !tc.over && (err != nil || answers != 1) {
				t.Fatalf("retry: %v summaries=%d answers=%d", err, summaries, answers)
			}
		})
	}
}

func TestTurnStageHistoryThenStageAgain(t *testing.T) {
	const window = 8000
	h := History{Messages: []Message{
		{Role: "user", Text: "older history"}, {Role: "assistant", Text: strings.Repeat("旧", 1450)},
		{Role: "user", Text: "recent1"}, {Role: "assistant", Text: "ok"},
		{Role: "user", Text: "recent2"}, {Role: "assistant", Text: "ok"},
	}}
	body := string(raw(strings.Repeat("中", 690)))
	var runs, overflows, stages, committed int
	model := ModelFunc(func(_ context.Context, r Request) (Reply, error) {
		if len(r.Instructions) > 0 {
			data := r.Messages[0].Text
			if strings.Contains(data, "older history") {
				committed++
				if strings.Contains(data, "lookup") || strings.Contains(data, "current request") {
					t.Fatal("live exchange in committed handoff")
				}
				return Reply{Text: "committed summary"}, nil
			}
			stages++
			if !strings.Contains(data, "lookup") || strings.Contains(data, "current request") || strings.Contains(data, "stage-1") || stages > 1 && strings.Contains(data, `"batch-0"`) {
				t.Fatal("stage summary reused an already folded exchange")
			}
			return Reply{Text: fmt.Sprintf("stage-%d", stages)}, nil
		}
		if runs == 2 && overflows < 2 {
			overflows++
			return Reply{}, ErrContextOverflow
		}
		if overflows == 2 {
			if r.Messages[5].Text != "current request" || !strings.Contains(r.Messages[0].Text, "committed summary") || !strings.Contains(r.Messages[6].Text, "stage-1") || strings.Contains(string(raw(r.Messages)), `"batch-0"`) {
				t.Fatal("committed prefix resurrected an exchange or lost the installed stage")
			}
		}
		if stages == 2 {
			if !strings.Contains(r.Messages[7].Text, "stage-2") || r.Messages[len(r.Messages)-1].Text != body {
				t.Fatal("missing next stage or latest batch")
			}
			return Reply{Text: "done"}, nil
		}
		return Reply{Calls: []ProposedCall{{CallID: fmt.Sprintf("batch-%d", runs), Tool: r.Tools[0].Ref, Args: json.RawMessage(`{}`)}}}, nil
	})
	a, err := NewAgent(AgentConfig{Model: model, Tools: stageTools(t, &runs, body), ContextWindow: window, MaxSteps: 20})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.RunTurn(t.Context(), h, Message{Text: "current request"})
	if err != nil || stages != 2 || committed != 1 || out.TurnCompactions != 2 || len(out.History.Compactions) != 1 || out.Compaction.Count != len(h.Messages) || len(out.History.Messages) != 8+runs*2 {
		t.Fatalf("alternating installs: %v stages=%d history=%d tools=%d", err, stages, committed, runs)
	}
	if _, err := out.History.Context(); err != nil {
		t.Fatal(err)
	}
	t.Logf("stage -> committed -> stage: %d executions, %d raw messages, %d committed boundary", runs, len(out.History.Messages), committed)
}

func TestTurnStageProtectedProtocolShapes(t *testing.T) {
	const window = 8192
	model := dispatchBudgetModel{window: window}
	body := string(raw(strings.Repeat("文", 450)))
	messages := []Message{{Role: "user", Text: "goal"}}
	messages = append(messages, stageExchange("one", body)...)
	messages = append(messages, stageExchange("two", body)...)
	thinking := "plain"
	plain := signedTurn{Index: 1, Digest: digest(raw(messages[1])), Thinking: &thinking}
	for _, tc := range []struct {
		name   string
		owner  string
		signed []signedTurn
	}{
		{"empty", "budget-model", nil},
		{"wrong-owner", "wrong", []signedTurn{plain}},
		{"duplicate", "budget-model", []signedTurn{plain, plain}},
		{"invalid-digest", "budget-model", []signedTurn{{Index: 1, Digest: "invalid", Thinking: &thinking}}},
		{"signature", "budget-model", []signedTurn{{Index: 1, Digest: plain.Digest, Thinking: &thinking, Signatures: map[int]string{0: "opaque"}}}},
		{"gemini", "budget-model", []signedTurn{{Index: 1, Digest: plain.Digest, Thoughts: []thoughtPart{{Signature: "signature"}}}}},
		{"anthropic", "budget-model", []signedTurn{{Index: 1, Digest: plain.Digest, Blocks: []thinkingBlock{{Data: "opaque"}}}}},
		{"responses", "budget-model", []signedTurn{{Index: 1, Digest: plain.Digest, Responses: []ResponseReasoning{{EncryptedContent: "opaque"}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{Messages: cloneMessages(messages)}.WithProtocol(&ProtocolState{Owner: tc.owner, Signed: tc.signed})
			before := CloneRequest(req)
			budget, err := FitContext(&req, model, window, nil, nil)
			if err == nil {
				_, err = PlanTurnCompaction(req, 0, window, budget, true)
			}
			if !errors.Is(err, ErrDenied) || !reflect.DeepEqual(before, req) {
				t.Fatal("unsafe protocol edited or accepted", err)
			}
		})
	}
}

func TestTurnStageCommittedTarget(t *testing.T) {
	const window = 10000
	var h History
	for i := range 15 {
		h.Messages = append(h.Messages, Message{Role: "user", Text: fmt.Sprintf("ask-%d", i)}, Message{Role: "assistant", Text: strings.Repeat("旧", 500)})
	}
	input := Message{Role: "user", Text: strings.Repeat("新", 930)}
	before := EstimateContextTokens(Request{Messages: Assemble(h.Messages, input)})
	var after, summaries int
	model := dispatchBudgetModel{window: window, ModelFunc: func(_ context.Context, req Request) (Reply, error) {
		if len(req.Instructions) > 0 {
			summaries++
			return Reply{Text: "older turns"}, nil
		}
		after = EstimateContextTokens(req)
		if len(req.Messages) != 22 || req.Messages[1].Text != "ask-5" || req.Messages[len(req.Messages)-1].Text != input.Text {
			t.Fatal("unexpected retained history")
		}
		return Reply{Text: "done"}, nil
	}}
	out, err := RunTurn(t.Context(), model, h, input)
	if err != nil || before < 8500 || after < 6000 || after > 6500 || summaries != 1 || out.TurnCompactions != 0 || out.Compaction == nil || out.Compaction.Through != 10 || len(out.History.Messages) != 32 {
		t.Fatalf("history target: %d -> %d, summaries=%d, error=%v", before, after, summaries, err)
	}
	t.Logf("committed history: %d -> %d/%d, retained ten complete recent turns", before, after, window)
}

func TestTurnStagePageDependencies(t *testing.T) {
	const window = 16_000
	body := strings.Repeat("界", 1200)
	source := func(id string) []Message {
		return stageExchange("source-"+id, string(raw(map[string]any{"truncated": true, "result_id": id, "bytes": 12000, "head": body})))
	}
	page := func(id string, offset int, last bool) []Message {
		data := map[string]any{"bytes": 7200, "offset": offset, "text": body}
		if !last {
			data["next_offset"] = offset + len(body)
		}
		xs := stageExchange(fmt.Sprintf("page-%s-%d", id, offset), string(raw(data)))
		xs[0].Parts[0].Tool.Name, xs[1].Parts[0].Tool.Name = "result_read", "result_read"
		xs[0].Parts[0].Text = string(raw(map[string]any{"result_id": id, "offset": offset}))
		return xs
	}
	messages := []Message{{Role: "user", Text: "keep"}}
	messages = append(messages, source("active")...)
	messages = append(messages, page("active", 0, false)...)
	active := cloneMessages(messages[1:])
	messages = append(messages, stageExchange("unrelated", string(raw(body)))...)
	messages = append(messages, source("complete")...)
	messages = append(messages, page("complete", 0, false)...)
	messages = append(messages, page("complete", 3600, true)...)
	messages = append(messages, stageExchange("last", `"last"`)...)
	messages = append(messages, Message{Role: "user", Text: "continue at the returned cursor"})
	full := Request{Messages: messages}
	trimmed, changed := TrimToolResultsForPressure(full, 13600, 13900)
	if !changed || !reflect.DeepEqual(active, trimmed.Messages[1:5]) || trimmed.Messages[6].Text == messages[6].Text {
		t.Fatal("pressure trimming disturbed the live page or missed an unrelated batch")
	}
	budget := ContextBudget{Before: 14900, Tokens: 13900, Soft: 13600, Target: 10000, Hard: 16000}
	plan, err := PlanTurnCompaction(full, 0, window, budget, false)
	if err != nil || plan.Batches != 4 {
		t.Fatal("expected the unrelated and completed exchanges only", plan.Batches, err)
	}
	chunks := strings.Join(plan.Summary.Chunks, "")
	if strings.Contains(chunks, "active") || !strings.Contains(chunks, "unrelated") || !strings.Contains(chunks, "page-complete-0") || !strings.Contains(chunks, "page-complete-3600") {
		t.Fatal("wrong page dependencies")
	}
	for !plan.Summary.Done() {
		if err := plan.Summary.Accept(Reply{Text: "completed earlier reads"}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := plan.Install(messages, nil)
	if err != nil || !reflect.DeepEqual(active, out[1:5]) || out[len(out)-1].Text != messages[len(messages)-1].Text {
		t.Fatal("lost locator, page, cursor or inbox", err)
	}
	if _, err = PlanTurnCompaction(Request{Messages: out}, 0, window, budget, true); !errors.Is(err, ErrNotFound) {
		t.Fatal("an active source alone is not safe to summarize", err)
	}
	out = append(out, page("active", 3600, true)...)
	out = append(out, stageExchange("after", `true`)...)
	next, err := PlanTurnCompaction(Request{Messages: out}, 0, window, budget, true)
	if err != nil || !strings.Contains(strings.Join(next.Summary.Chunks, ""), "source-active") {
		t.Fatal("completed source remained pinned", err)
	}
}

func TestTurnStageProtectedMessagesAndInbox(t *testing.T) {
	const window = 8000
	body := string(raw(strings.Repeat("甲", 300)))
	messages := []Message{{Role: "system", Text: "policy"}, {Role: "user", Text: "goal"}}
	messages = append(messages, stageExchange("parallel", body, body)...)
	retained := []Message{{Role: "user", Text: "do not push"}, {Role: "developer", Text: "rule"}}
	retained = append(retained, stageExchange("waiting", `{"state":"Pending","approval_id":"p"}`)...)
	retained = append(retained, stageExchange("lost", `{"state":"Unknown"}`)...)
	partial := stageExchange("unfinished", body, body)
	retained = append(retained, partial[:2]...)
	failed := stageExchange("failure", body)
	failed[1].Parts[0].Failed = true
	retained = append(retained, failed...)
	messages = append(messages, retained...)
	messages = append(messages, stageExchange("older", body)...)
	latest := stageExchange("latest", body, body)
	messages = append(messages, latest...)
	messages = append(messages, Message{Role: "user", Text: "already consumed"})
	inbox := Message{Role: "user", Text: "new inbox"}
	full := Request{Messages: Assemble(messages, inbox)}
	before := CloneRequest(full)
	bound := 7200
	budget, err := FitContext(&full, nil, window, nil, func(*Request) (*int, error) { return &bound, nil })
	if err != nil || budget.Before != bound {
		t.Fatal(budget, err)
	}
	plan, err := PlanTurnCompaction(before, 1, window, budget, false)
	if err != nil || plan.Batches != 2 {
		t.Fatal(plan.Batches, err)
	}
	input := strings.Join(plan.Summary.Chunks, "")
	for _, key := range []string{"parallel-0", "parallel-1", "older-0"} {
		if !strings.Contains(input, key) {
			t.Fatal("missing actual evidence", key)
		}
	}
	for _, private := range []string{"policy", "goal", "do not push", "rule", "waiting-", "lost-", "unfinished-", "failure-", "latest-", "already consumed", "new inbox"} {
		if strings.Contains(input, private) {
			t.Fatal("unsafe summary input", private)
		}
	}
	for !plan.Summary.Done() {
		if err := plan.Summary.Accept(Reply{Text: "evidence parallel-0"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, src := range [][]Message{messages, before.Messages} {
		view, err := plan.Install(src, nil)
		if err != nil || !reflect.DeepEqual(view[:2], src[:2]) || !strings.HasPrefix(view[2].Text, turnHandoffLabel) || !reflect.DeepEqual(view[3:3+len(retained)], retained) || !reflect.DeepEqual(view[3+len(retained):], src[plan.Count-len(latest):]) {
			t.Fatalf("protected data changed (len=%d): %v", len(src), err)
		}
	}
	tampered := cloneMessages(messages)
	tampered[3].Parts[0].Text = `"changed"`
	if _, err := plan.Install(tampered, nil); !errors.Is(err, ErrConflict) {
		t.Fatal("stale source accepted", err)
	}
	if _, err := plan.Install(messages, &ProtocolState{}); !errors.Is(err, ErrDenied) {
		t.Fatal("protocol change accepted", err)
	}
}
