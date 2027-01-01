package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

// Compare what the model receives. Session IDs, instructions and archive
// references belong to the host and need not match the standalone transcript.
func TestTurnLoopParity(t *testing.T) {
	for _, tc := range []turnParityCase{
		{"ordinary", 3000, 1000, false, "ask pair latest"},
		{"trim-below-target", 3000, 17000, false, "ask pair trimmed"},
		{"trim-above-target", 13000, 17000, false, "ask pair summary stage"},
		{"overflow-after-tools", 3000, 1000, true, "ask pair summary retry latest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			standalone := tc.run(t, "core")
			managed := tc.run(t, "app")
			if !slices.Equal(standalone, managed) {
				t.Error("different tool results reached the models")
			}
		})
	}
}

// Replacing an old receipt invalidates calibration. A larger local refit
// must not immediately rearm a failed summary on the unchanged request.
func TestTurnRearmAfterHigherRefit(t *testing.T) {
	f := executionFrame{AutoCompactionCount: 1, SummarySkipped: true, CompactionRearmPending: true}
	b := core.ContextBudget{Before: 8500, Soft: 8500, Target: 6250, Tokens: 11000, Hard: 8750}
	req := core.Request{Messages: []core.Message{{Role: "user", Text: "continue"}}}
	planned, err := (&Engine{}).maybeCompact(t.Context(), taskRow{}, runRow{}, &f, req, 10000, b, nil)
	if err != nil || planned || f.CompactionRearmPending || b.CompactionArmed(f.AutoCompactionCount, f.CompactionRearmAt, f.SummarySkipped) {
		t.Fatalf("unchanged request rearmed at %d after refit to %d: %v", f.CompactionRearmAt, b.Tokens, err)
	}
}

type turnParityCase struct {
	name          string
	historyTokens int
	measured      int64 // input receipt on the reply proposing the latest batch
	overflow      bool
	want          string
}

func (tc turnParityCase) run(t *testing.T, runtime string) []core.Part {
	t.Helper()
	ctx := integrationContext(t)
	const window = 20_000
	const input = "continue"
	history := core.History{Messages: []core.Message{
		{ID: "u", Role: "user", Text: "previous"},
		{ID: "a", Role: "assistant", Text: strings.Repeat("旧", tc.historyTokens)},
	}}
	bodies := []json.RawMessage{raw(strings.Repeat("界", 6000)), raw("short"), raw("latest")}
	pair := []core.ProposedCall{turnCompactionCall(1), turnCompactionCall(2)}
	var executions atomic.Int32
	tools := turnCompactionTools(t, func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
		var arg struct{ Index int }
		if json.Unmarshal(args, &arg) != nil || arg.Index < 1 || arg.Index > len(bodies) {
			return nil, core.ErrInvalid
		}
		executions.Add(1)
		return bodies[arg.Index-1], nil
	})

	var trace []string
	var views []core.Part
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			trace = append(trace, "summary")
			if len(req.Tools) != 0 {
				return core.Reply{}, core.ErrInvalid
			}
			return core.Reply{Text: "HANDOFF"}, nil
		}
		ms := req.Messages
		ids, err := turnCompactionPairs(ms)
		if err != nil || !slices.ContainsFunc(ms, func(m core.Message) bool { return m.Role == "user" && m.Text == input }) {
			return core.Reply{}, fmt.Errorf("invalid request: %v, calls %v", err, ids)
		}
		for _, m := range ms {
			if m.Role == "tool" {
				views = append(views, m.Parts[0])
			}
		}
		last := ms[len(ms)-1]
		switch strings.Join(ids, " ") {
		case "":
			if len(ms) != 3 || ms[1].Text != history.Messages[1].Text || last.Text != input {
				return core.Reply{}, core.ErrConflict
			}
			trace = append(trace, "ask")
			return core.Reply{Calls: pair}, nil
		case "call-1 call-2":
			cost, err := projectionBatchCost(ms, pair, window/10)
			if err != nil || cost <= 1024 || !strings.Contains(ms[len(ms)-2].Text, `"truncated":true`) || last.Text != string(bodies[1]) {
				return core.Reply{}, fmt.Errorf("bad first preview: cost=%d err=%v", cost, err)
			}
			if strings.Contains(ms[0].Text, "HANDOFF") {
				trace = append(trace, "retry")
			} else {
				trace = append(trace, "pair")
			}
			if tc.overflow {
				tc.overflow = false
				return core.Reply{}, fmt.Errorf("provider: %w", core.ErrContextOverflow)
			}
			return core.Reply{Calls: []core.ProposedCall{turnCompactionCall(3)}, Usage: costUsage(tc.measured, 1, 0)}, nil
		case "call-1 call-2 call-3":
			// Measure only the old long result. Its short sibling and the
			// latest exchange must survive the pressure pass unchanged.
			cost, err := projectionBatchCost(ms[:len(ms)-3], pair[:1], window/10)
			if err != nil || ms[len(ms)-3].Text != string(bodies[1]) {
				return core.Reply{}, core.ErrConflict
			}
			if cost <= 512 {
				trace = append(trace, "trimmed")
			} else if ms[len(ms)-4].Text == views[0].Text {
				trace = append(trace, "latest")
			} else {
				return core.Reply{}, fmt.Errorf("unexpected old result size %d", cost)
			}
		case "call-3":
			if !strings.Contains(ms[len(ms)-3].Text, "HANDOFF") || ms[1].Text != history.Messages[1].Text {
				return core.Reply{}, core.ErrConflict
			}
			trace = append(trace, "stage")
		default:
			return core.Reply{}, fmt.Errorf("unexpected calls %v", ids)
		}
		if last.Text != string(bodies[2]) {
			return core.Reply{}, core.ErrConflict
		}
		return core.Reply{Text: "done"}, nil
	})

	if runtime == "core" {
		a, err := core.NewAgent(core.AgentConfig{Model: model, Tools: tools, ContextWindow: window})
		if err != nil {
			t.Fatal(err)
		}
		result, err := a.RunTurn(ctx, history, core.Message{Role: "user", Text: input})
		if err != nil || result.Reply.Text != "done" || len(result.History.Messages) != 9 || result.History.Messages[4].Text != string(bodies[0]) {
			t.Fatalf("core: %v trace=%v history=%d", err, trace, len(result.History.Messages))
		}
	} else {
		var saved []core.Message
		store := HistoryFuncs{
			Load: func(context.Context, string) ([]core.Message, error) { return history.Clone().Messages, nil },
			Save: func(_ context.Context, _ string, delta []core.Message) error {
				saved = append(saved, delta...)
				return nil
			},
		}
		e := mustOpen(t, Config{Model: model, Tools: tools, ContextWindow: window, History: store})
		result, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, input)
		if err != nil || result.State != "Succeeded" || result.Text != "done" || result.Usage.Calls != int64(len(trace)) {
			t.Fatalf("app: %v %s trace=%v calls=%d", err, result.Reason, trace, result.Usage.Calls)
		}
		if len(saved) != 2 || saved[0].Text != input || saved[1].Text != "done" {
			t.Fatalf("app committed %d messages, want input and final answer", len(saved))
		}
		rows := bucketRows[callRow](t, e, "tool_calls")
		if len(rows) != 3 || !slices.ContainsFunc(rows, func(c callRow) bool { return c.ModelCallID == "call-1" && string(c.Result.Data) == string(bodies[0]) }) {
			t.Fatal("app lost the original tool receipts")
		}
	}
	t.Logf("%s: %v, %d executions", runtime, trace, executions.Load())
	if strings.Join(trace, " ") != tc.want || executions.Load() != 3 {
		t.Errorf("%s: trace=%v want %s, executions=%d", runtime, trace, tc.want, executions.Load())
	}
	return views
}
