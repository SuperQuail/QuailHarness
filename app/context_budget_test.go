package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type dispatchBudgetModel struct {
	costTestModel
	window, output int
}

func (m dispatchBudgetModel) ContextWindow() int   { return m.window }
func (m dispatchBudgetModel) MaxOutputTokens() int { return m.output }

func TestDispatchBudgetAppAndCoreLimits(t *testing.T) {
	for _, input := range []int{800, 801} {
		t.Run(fmt.Sprint(input), func(t *testing.T) {
			ctx := integrationContext(t)
			var calls atomic.Int32
			model := dispatchBudgetModel{window: 2000, output: 1200, costTestModel: costTestModel{
				estimate: func(context.Context, core.Request) (core.Usage, error) {
					return costUsage(int64(input), 1200, 0), nil
				},
				ModelFunc: func(_ context.Context, req core.Request) (core.Reply, error) {
					calls.Add(1)
					return core.Reply{Text: req.Messages[0].Text, Usage: costUsage(10, 1, 0)}, nil
				},
			}}
			if core.ContextLimit(model, 8000) != 2000 || core.ContextLimit(model, 1000) != 1000 ||
				core.ContextReserve(model, 2000) != 1200 || core.CompactionThreshold(model, 2000) != 800 {
				t.Fatal("inconsistent capacity or output reserve")
			}
			agent, err := core.NewAgent(core.AgentConfig{Model: model, ContextWindow: 8000})
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Repeat("界", input-4)
			out, coreErr := agent.Run(ctx, text)
			e := mustOpen(t, Config{Model: model, ContextWindow: 8000})
			s := mustCreate(t, e, SessionConfig{Budget: Budget{Tokens: 5000}})
			result, err := s.Chat(ctx, "unchanged")
			if err != nil {
				t.Fatal(err)
			}
			if input == 800 {
				if coreErr != nil || out.Text != text || result.Text != "unchanged" || calls.Load() != 2 {
					t.Fatalf("exact fit: core=%v app=%s calls=%d", coreErr, result.Reason, calls.Load())
				}
			} else if !errors.Is(coreErr, core.ErrLimit) || result.State != "Failed" || !strings.Contains(result.Reason, core.ErrLimit.Error()) || calls.Load() != 0 || result.Usage.Calls != 0 {
				t.Fatalf("over limit: core=%v app=%s calls=%d", coreErr, result.Reason, calls.Load())
			}
		})
	}
}

func TestDispatchBudgetAppRefitsTrimmedRequest(t *testing.T) {
	ctx := integrationContext(t)
	tools := core.NewToolRegistry()
	old := raw(strings.Repeat("旧", 1500))
	var executions, probes, refits atomic.Int32
	if err := tools.Register(core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Lookup", Schema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (json.RawMessage, error) {
			if executions.Add(1) == 1 {
				return old, nil
			}
			return raw("latest"), nil
		}); err != nil {
		t.Fatal(err)
	}
	model := dispatchBudgetModel{window: 20_000, output: 4000, costTestModel: costTestModel{
		estimate: func(_ context.Context, req core.Request) (core.Usage, error) {
			if len(req.Messages) != 5 {
				return costUsage(100, 10, 0), nil
			}
			if req.Messages[2].Text == string(old) {
				probes.Add(1)
				// Only the bound including cache reads exceeds both the
				// remaining run budget and the model's 16k pressure line.
				u := costUsage(15_000, 10, 0)
				read := int64(1200)
				u.CacheReadTokens = &read
				return u, nil
			}
			refits.Add(1)
			return costUsage(222, 10, 0), nil
		},
		ModelFunc: func(_ context.Context, req core.Request) (core.Reply, error) {
			switch len(req.Messages) {
			case 1, 3:
				id := fmt.Sprint(len(req.Messages))
				return core.Reply{Calls: []core.ProposedCall{callForTest(id, "lookup", "{}")}, Usage: costUsage(90, 5, 0)}, nil
			case 5:
				m := req.Messages[2]
				if req.Messages[0].Text != "preserve" || m.Text == string(old) || m.Parts[0].Text != m.Text ||
					!json.Valid([]byte(m.Text)) || m.Parts[0].CallID != "1" || req.Messages[4].Text != `"latest"` {
					return core.Reply{}, errors.New("incorrect fitted request")
				}
				return core.Reply{Text: "done", Usage: costUsage(200, 5, 0)}, nil
			}
			return core.Reply{}, core.ErrInvalid
		},
	}}
	e := mustOpen(t, Config{Model: model, Tools: tools})
	s := mustCreate(t, e, SessionConfig{Budget: Budget{Tokens: 16_000}})
	r, err := s.Chat(ctx, "preserve")
	if err != nil || r.State != "Succeeded" || r.Text != "done" || r.Usage.Calls != 3 || probes.Load() != 1 || refits.Load() != 1 || executions.Load() != 2 {
		t.Fatalf("fit: %s %v calls=%d probes=%d refits=%d tools=%d", r.Reason, err, r.Usage.Calls, probes.Load(), refits.Load(), executions.Load())
	}
	status, err := e.Runs().Status(ctx, r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	readings := contextReadings(t, compactionTrace(t, ctx, e, r.RunID), status.TaskID)
	if len(readings) != 6 || readings[4].Source != ContextUpperBound || readings[4].UsedTokens != 222 ||
		readings[4].Soft != 16000 || readings[4].Hard != 16000 || readings[5].Source != ContextMeasured || readings[5].UsedTokens != 200 {
		t.Fatal("expected only the admitted bound and its receipt", readings)
	}
	var final bool
	for _, snap := range bucketRows[ContextReport](t, e, "context_snapshots") {
		if snap.Tokens != nil && *snap.Tokens == 222 {
			final = true
		}
	}
	if !final {
		t.Fatal("snapshot missed the final input upper bound")
	}
	for _, call := range bucketRows[callRow](t, e, "tool_calls") {
		if call.ModelCallID == "1" && string(call.Result.Data) == string(old) {
			return
		}
	}
	t.Fatal("lost original tool receipt")
}

func TestDispatchBudgetAppRefitsPageAcrossRestart(t *testing.T) {
	const actual = 3300
	window := 4000
	ctx := integrationContext(t)
	store := newRestartStore()
	tools := core.NewToolRegistry()
	original := raw(strings.Repeat("界🦆", 4000))
	var executions, previews, pages atomic.Int32
	if err := tools.Register(core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Lookup", Schema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (json.RawMessage, error) {
			executions.Add(1)
			return original, nil
		}); err != nil {
		t.Fatal(err)
	}
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		n := len(req.Messages)
		if n == 1 {
			return core.Reply{Calls: []core.ProposedCall{callForTest("lookup", "lookup", "{}")}, Usage: costUsage(actual, 1, 0)}, nil
		}
		base := req
		base.Messages = req.Messages[:n-2]
		calibrated := actual + core.EstimateContextTokens(req) - core.EstimateContextTokens(base)
		if calibrated > window-window/8 || req.Messages[0].Text != "read" {
			return core.Reply{}, fmt.Errorf("invalid dispatch with calibrated input %d", calibrated)
		}
		m := req.Messages[n-1]
		if len(m.Parts) != 1 || m.Text != m.Parts[0].Text || m.Parts[0].Failed {
			return core.Reply{}, errors.New("invalid result")
		}
		if n == 3 {
			var v struct {
				ID        string `json:"result_id"`
				Bytes     int
				Truncated bool
			}
			if json.Unmarshal([]byte(m.Text), &v) != nil || len(v.ID) != 32 || v.Bytes != len(original) || !v.Truncated {
				return core.Reply{}, errors.New("refit lost locator or original byte count")
			}
			previews.Add(1)
			args := raw(map[string]any{"result_id": v.ID, "offset": 0, "limit": 4096})
			return core.Reply{Calls: []core.ProposedCall{callForTest("page", "result_read", string(args))}, Usage: costUsage(actual, 1, 0)}, nil
		}
		var p struct {
			Bytes, Offset int
			Text          string
			Next          int `json:"next_offset"`
		}
		if n != 5 || json.Unmarshal([]byte(m.Text), &p) != nil || p.Bytes != len(original) || p.Offset != 0 || p.Next <= 0 || p.Next >= 4096 || p.Next != len(p.Text) || p.Text != string(original[:p.Next]) {
			return core.Reply{}, errors.New("page cursor skipped data on refit")
		}
		pages.Add(1)
		return core.Reply{Text: "done"}, nil
	})
	cfg := Config{Store: store, ContextWindow: window, Model: model, Tools: tools, Toolset: toolset.Only("result_read")}
	e := mustOpen(t, cfg)
	r, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, "read")
	if err != nil || r.State != "Succeeded" || r.Usage.Calls != 3 {
		t.Fatalf("first run: %v %s calls=%d", err, r.Reason, r.Usage.Calls)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Store = store.first(t, func(reader Reader) bool {
		frames, err := rows[executionFrame](reader, "frames")
		return err == nil && len(frames) == 1 && !frames[0].InFlight && frames[0].Pending == nil && len(frames[0].Messages) == 3
	})
	window = 3920 // The stored first projection was made with a larger window.
	cfg.ContextWindow = window
	reopened := mustOpen(t, cfg)
	resumed, err := reopened.Runs().Wait(ctx, r.RunID)
	if err != nil || resumed.State != "Succeeded" || resumed.Usage.Calls != 3 || executions.Load() != 1 || previews.Load() != 2 || pages.Load() != 2 {
		t.Fatalf("resumed: %v %s calls=%d tools=%d previews=%d pages=%d", err, resumed.Reason, resumed.Usage.Calls, executions.Load(), previews.Load(), pages.Load())
	}
}

func TestDispatchBudgetAppRejectsUnrepresentableBatch(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalid=%t", invalid), func(t *testing.T) {
			ctx := integrationContext(t)
			const count = 12
			var calls, executions atomic.Int32
			tools := core.NewToolRegistry()
			if err := tools.Register(core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Lookup", Schema: json.RawMessage(`{"type":"object","required":["value"]}`)},
				func(context.Context, json.RawMessage) (json.RawMessage, error) {
					executions.Add(1)
					return raw(strings.Repeat("界", 200)), nil
				}); err != nil {
				t.Fatal(err)
			}
			model := core.ModelFunc(func(_ context.Context, _ core.Request) (core.Reply, error) {
				if calls.Add(1) != 1 {
					return core.Reply{}, errors.New("unexpected second dispatch")
				}
				var reply core.Reply
				for i := range count {
					args := `{"value":1}`
					if invalid {
						args = `{}`
					}
					reply.Calls = append(reply.Calls, callForTest(fmt.Sprint(i), "lookup", args))
				}
				return reply, nil
			})
			e := mustOpen(t, Config{Model: model, Tools: tools, ContextWindow: 400})
			r, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, "ask")
			want := int32(count)
			if invalid {
				want = 0
			}
			if err != nil || r.State != "Failed" || r.Reason != core.ErrLimit.Error() || r.Usage.Calls != 1 || calls.Load() != 1 || executions.Load() != want {
				t.Fatalf("rejected batch: %s %v calls=%d tools=%d", r.Reason, err, calls.Load(), executions.Load())
			}
		})
	}
}
