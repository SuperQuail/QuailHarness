package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func turnCompactionTools(t *testing.T, fn core.Handler) *core.ToolRegistry {
	t.Helper()
	reg := core.NewToolRegistry()
	def := core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Read the selected record.", Schema: raw(map[string]string{"type": "object"})}
	if err := reg.Register(def, fn); err != nil {
		t.Fatal(err)
	}
	return reg
}

func turnCompactionCall(i int) core.ProposedCall {
	return callForTest(fmt.Sprintf("call-%d", i), "lookup", fmt.Sprintf(`{"index":%d}`, i))
}

// Validate complete exchanges in the actual model request, including
// multi-call proposals. Neither side of a pair can survive on its own.
func turnCompactionPairs(messages []core.Message) ([]string, error) {
	var ids []string
	for i := 0; i < len(messages); i++ {
		m := messages[i]
		if m.Role == "tool" {
			return nil, fmt.Errorf("orphan tool at %d", i)
		}
		for _, p := range m.Parts {
			if p.Kind != "tool_call" {
				continue
			}
			i++
			if m.Role != "assistant" || i >= len(messages) || messages[i].Role != "tool" || len(messages[i].Parts) != 1 {
				return nil, fmt.Errorf("missing result %s", p.CallID)
			}
			r := messages[i].Parts[0]
			if r.Kind != "tool_result" || r.CallID != p.CallID || r.Tool != p.Tool || r.Text != messages[i].Text || !json.Valid([]byte(r.Text)) {
				return nil, fmt.Errorf("mismatched result %s", p.CallID)
			}
			ids = append(ids, r.CallID)
		}
	}
	return ids, nil
}

func TestAppTurnCompactionFirstTask(t *testing.T) {
	const window = 10_000
	const initial, correction, later = "investigate and fix", "keep the original files", "report only after verification"
	const handoff = "EARLY_FINDINGS"
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var tools, summaries, ordinary, after atomic.Int32
	enteredTool, releaseTool := make(chan struct{}), make(chan struct{})
	enteredSummary, releaseSummary := make(chan struct{}), make(chan struct{})
	body := func(i int) json.RawMessage { return raw(fmt.Sprintf("record-%d ", i) + strings.Repeat("界", 770)) }
	reg := turnCompactionTools(t, func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		var input struct{ Index int }
		if json.Unmarshal(args, &input) != nil || input.Index != int(tools.Add(1)) {
			return nil, errors.New("replayed or reordered tool")
		}
		if input.Index == 4 {
			close(enteredTool)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-releaseTool:
			}
		}
		return body(input.Index), nil
	})
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			if len(req.Tools) != 0 || len(req.Messages) != 1 || core.EstimateContextTokens(req) > window {
				return core.Reply{}, errors.New("unsafe summary dispatch")
			}
			if summaries.Add(1) == 1 {
				close(enteredSummary)
				select {
				case <-ctx.Done():
					return core.Reply{}, ctx.Err()
				case <-releaseSummary:
				}
			}
			return core.Reply{Text: handoff, Usage: costUsage(700, 5, 1)}, nil
		}
		ordinary.Add(1)
		n := core.EstimateContextTokens(req)
		if n > window || req.Messages[0].Text != initial {
			return core.Reply{}, fmt.Errorf("lost input or exceeded window: %d", n)
		}
		ids, err := turnCompactionPairs(req.Messages)
		if err != nil {
			return core.Reply{}, err
		}
		count := int(tools.Load())
		if count >= 3 && !strings.Contains(string(raw(req.Messages)), correction) {
			return core.Reply{}, errors.New("dropped earlier user correction")
		}
		if strings.Contains(string(raw(req.Messages)), handoff) {
			if len(ids) < 2 || len(ids) >= count || ids[len(ids)-2] != fmt.Sprintf("call-%d", count-1) || ids[len(ids)-1] != fmt.Sprintf("call-%d", count) ||
				req.Messages[len(req.Messages)-1].Text != later || n > window-core.ContextReserve(nil, window) {
				return core.Reply{}, fmt.Errorf("invalid retained view: %d tokens, calls %v of %d", n, ids, count)
			}
			after.Store(int32(n))
			return core.Reply{Text: "verified"}, nil
		}
		if count > 16 {
			return core.Reply{}, errors.New("unbounded working context")
		}
		return core.Reply{Calls: []core.ProposedCall{turnCompactionCall(count + 1), turnCompactionCall(count + 2)}}, nil
	})
	store := newRestartStore()
	cfg := Config{Model: model, Tools: reg, ContextWindow: window, Store: store}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Send(ctx, initial)
	if err != nil {
		t.Fatal(err)
	}
	appendAt := func(entered, release chan struct{}, text string) {
		t.Helper()
		defer close(release)
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("did not reach append boundary", text, tools.Load(), summaries.Load())
		}
		run, err := e.Runs().Status(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		u := liveReading(t, ctx, s, r)
		if u.Compacting != (entered == enteredSummary) || u.RequestID == "" || u.Source == ContextMeasured {
			t.Fatal("summary did not preserve the ordinary request", u)
		}
		if _, err := e.Runs().Append(ctx, r.ID, text, Expect(run.Version)); err != nil {
			t.Fatal(err)
		}
	}
	appendAt(enteredTool, releaseTool, correction)
	appendAt(enteredSummary, releaseSummary, later)
	result, err := e.Runs().Wait(ctx, r.ID)
	if err != nil || result.State != "Succeeded" || result.Text != "verified" || result.Compaction != nil || result.CompactionInfo != nil || summaries.Load() == 0 || after.Load() == 0 {
		t.Fatal(err, result.State, result.Reason, summaries.Load(), after.Load())
	}
	if _, err := e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("stage leaked into context_heads: %v", err)
	}
	ms, err := s.Messages(ctx, Page{})
	if err != nil || len(ms.Items) != 2 || ms.Items[0].Text != initial || ms.Items[1].Text != "verified" {
		t.Fatal("stage changed formal messages", err, len(ms.Items))
	}
	calls := bucketRows[callRow](t, e, "tool_calls")
	if len(calls) != int(tools.Load()) {
		t.Fatal("lost tool receipts", len(calls), tools.Load())
	}
	for _, c := range calls {
		var arg struct{ Index int }
		if json.Unmarshal(c.Call.Args, &arg) != nil || c.Result.State != "Succeeded" || !bytes.Equal(c.Result.Data, body(arg.Index)) {
			t.Fatal("altered receipt", c.ModelCallID)
		}
	}
	if result.Usage.Calls != int64(ordinary.Load()+summaries.Load()) || len(bucketRows[UsageRecord](t, e, "usage_records")) != int(result.Usage.Calls) {
		t.Fatal("summary settlement mismatch", result.Usage.Calls, ordinary.Load(), summaries.Load())
	}
	checkReport := func(engine *Engine) {
		t.Helper()
		count := 0
		events := compactionTrace(t, ctx, engine, r.ID)
		readings := contextReadings(t, events, r.TaskID)
		if len(readings) < 4 {
			t.Fatal("missing turn summary readings", readings)
		}
		last := readings[len(readings)-4:]
		if !last[1].Compacting || last[1].RequestID != last[0].RequestID || last[1].UsedTokens != last[0].UsedTokens ||
			last[2].Compacting || last[2].RequestID != "" || last[3].Compacting || last[3].Source != ContextEstimate || last[3].UsedTokens != int(after.Load()) {
			t.Fatal("incorrect pre/post compaction usage", last)
		}
		for _, event := range events {
			switch event.Kind {
			case "context.compacted", "context.compaction.started":
				t.Fatal("unexpected history compaction")
			case "context.turn_compacted":
				count++
				var report turnCompactionReport
				if json.Unmarshal(event.Data, &report) != nil || report.TokensBefore < core.CompactionThreshold(model, window) ||
					report.TokensAfter != int(after.Load()) || report.Batches < 1 || report.Usage.Calls != int64(summaries.Load()) || bytes.Contains(event.Data, []byte(handoff)) {
					t.Fatal("wrong turn compaction statistics", report)
				}
				snap, err := engine.Context().Snapshot(ctx, event.TurnID)
				if err != nil || snap.Prefix == nil || snap.Prefix.Reason != "compacted" {
					t.Fatal("missing continuation snapshot", err)
				}
			}
		}
		if count != 1 {
			t.Fatalf("got %d turn compaction events", count)
		}
	}
	checkReport(e)
	t.Logf("%d tools, %d summary calls, %d model calls, post-install %d/%d tokens", tools.Load(), summaries.Load(), result.Usage.Calls, after.Load(), window)
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	initialTools, initialSummaries := tools.Load(), summaries.Load()
	before := 0
	// Restart on both sides of installation. The completed summary was
	// settled atomically, even when its replacement view was not yet saved.
	for _, installed := range []bool{false, true} {
		cfg.Store = store.first(t, func(reader Reader) bool {
			f, err := get[executionFrame](reader, "frames", r.TaskID)
			if err != nil || f.InFlight || f.Final != nil || f.Pending != nil || f.Summary != nil || f.HistoryLen != 0 {
				return false
			}
			if installed {
				return f.TurnSummary == nil && f.TurnCompactions == 1 && f.ContextAnchor == nil && f.CompactionRearmPending
			}
			before = f.SummaryBefore
			return f.TurnSummary != nil && f.TurnSummary.Summary.Done() && f.TurnCompactions == 0 && f.SummaryUsage.Calls == int64(initialSummaries)
		})
		if before < core.CompactionThreshold(model, window) || int(after.Load()) >= before {
			t.Fatal("incorrect full request pressure", before, after.Load())
		}
		t.Logf("installed=%t, full request %d -> %d tokens", installed, before, after.Load())
		reopened := mustOpen(t, cfg)
		resumed, err := reopened.Runs().Wait(ctx, r.ID)
		if err != nil || resumed.Text != "verified" || resumed.Usage.Calls != result.Usage.Calls || tools.Load() != initialTools || summaries.Load() != initialSummaries {
			t.Fatal("restart repeated settled work", installed, err, resumed.Reason, resumed.Usage.Calls, tools.Load(), summaries.Load())
		}
		checkReport(reopened)
		if err = reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAppTurnCompactionFallback(t *testing.T) {
	for _, scenario := range []string{"failure", "no-shrink", "hard-limit", "last-call"} {
		t.Run(scenario, func(t *testing.T) {
			var summaries, ordinary, tools atomic.Int32
			body := raw(strings.Repeat("原", 480))
			reg := turnCompactionTools(t, func(context.Context, json.RawMessage) (json.RawMessage, error) {
				tools.Add(1)
				return body, nil
			})
			model := costTestModel{
				estimate: func(_ context.Context, q core.Request) (core.Usage, error) {
					if !isSummary(q) && len(q.Messages) >= 5 {
						if scenario == "hard-limit" {
							return costUsage(9550, 10, 1), nil
						}
						return costUsage(8550, 10, 1), nil
					}
					return costUsage(1000, 10, 1), nil
				},
				ModelFunc: func(_ context.Context, q core.Request) (core.Reply, error) {
					if isSummary(q) {
						summaries.Add(1)
						if scenario == "no-shrink" {
							return core.Reply{Text: strings.Repeat("长", 1200), Usage: costUsage(800, 5, 1)}, nil
						}
						return core.Reply{Usage: costUsage(800, 5, 1)}, context.DeadlineExceeded
					}
					step := int(ordinary.Add(1))
					ids, err := turnCompactionPairs(q.Messages)
					if err != nil || len(ids) != step-1 || step > 1 && q.Messages[2].Text != string(body) {
						return core.Reply{}, errors.New("lost original view on fallback")
					}
					if step < 3 || step == 3 && scenario != "last-call" {
						return core.Reply{Calls: []core.ProposedCall{turnCompactionCall(step)}, Usage: costUsage(50, 2, 1)}, nil
					}
					return core.Reply{Text: "kept", Usage: costUsage(50, 2, 1)}, nil
				},
			}
			limits := Budget{Tokens: 60_000}
			if scenario == "last-call" {
				limits.Calls = 3
			}
			e := mustOpen(t, Config{Model: model, Tools: reg, ContextWindow: 10_000})
			s := mustCreate(t, e, SessionConfig{Budget: limits})
			res, err := s.Chat(integrationContext(t), "preserve")
			if err != nil || res.Compaction != nil || len(bucketRows[turnHandoff](t, e, turnHandoffBucket)) != 0 {
				t.Fatal("fallback published a handoff", err, res.Reason)
			}
			switch scenario {
			case "hard-limit":
				if res.State != "Failed" || !strings.Contains(res.Reason, core.ErrLimit.Error()) || summaries.Load() != 1 || ordinary.Load() != 2 || tools.Load() != 2 {
					t.Fatal("over-limit dispatch or repeated failed summary", res.State, res.Reason, summaries.Load(), ordinary.Load(), tools.Load())
				}
			case "last-call":
				if res.Text != "kept" || summaries.Load() != 0 || ordinary.Load() != 3 {
					t.Fatal("summary consumed answer budget", res.Reason, summaries.Load(), ordinary.Load())
				}
			default:
				if res.Text != "kept" || summaries.Load() != 1 || ordinary.Load() != 4 || tools.Load() != 3 || res.Usage.Calls != 5 {
					t.Fatal("fallback failed to rearm", res.Reason, summaries.Load(), ordinary.Load(), tools.Load())
				}
			}
		})
	}
}

type turnProtocolModel struct{ core.ModelFunc }

func (turnProtocolModel) ProtocolIdentity() string { return "turn-model" }

func TestAppTurnCompactionOverflow(t *testing.T) {
	for _, scenario := range []string{"recover", "protected", "one-batch", "failed-summary", "short"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := integrationContext(t)
			var tools, summaries, requests atomic.Int32
			reg := turnCompactionTools(t, func(context.Context, json.RawMessage) (json.RawMessage, error) {
				tools.Add(1)
				return raw(strings.Repeat("early evidence ", 250)), nil
			})
			var prefix []core.Message
			model := turnProtocolModel{func(_ context.Context, req core.Request) (core.Reply, error) {
				if isSummary(req) {
					summaries.Add(1)
					if scenario == "failed-summary" {
						return core.Reply{}, core.ErrContextOverflow
					}
					return core.Reply{Text: "internal stage"}, nil
				}
				step := int(requests.Add(1))
				ids, err := turnCompactionPairs(req.Messages)
				if err != nil {
					return core.Reply{}, err
				}
				if step <= 3 && (len(req.Messages) < len(prefix) || len(prefix) > 0 && !bytes.Equal(raw(req.Messages[:len(prefix)]), raw(prefix))) {
					return core.Reply{}, errors.New("unexpected prefix change")
				}
				prefix = req.Messages
				if step == 1 || step == 2 && scenario != "one-batch" {
					reply := core.Reply{Calls: []core.ProposedCall{turnCompactionCall(step)}}
					if scenario == "protected" {
						reply = reply.WithResponseReasoning(req, "turn-model", []core.ResponseReasoning{{ID: "item", EncryptedContent: "opaque"}})
					}
					return reply, nil
				}
				if scenario == "short" {
					return core.Reply{Text: "normal"}, nil
				}
				if step <= 3 {
					if scenario == "protected" && len(req.ResponseReasoning("turn-model", 1)) != 1 {
						return core.Reply{}, errors.New("lost protocol")
					}
					return core.Reply{Usage: costUsage(321, 0, 1)}, core.ErrContextOverflow
				}
				if len(ids) != 1 || ids[0] != "call-2" || !strings.Contains(string(raw(req.Messages)), "internal stage") {
					return core.Reply{}, errors.New("unexpected emergency retry")
				}
				return core.Reply{Text: "recovered"}, nil
			}}
			e := mustOpen(t, Config{Model: model, Tools: reg, ContextWindow: 20_000})
			s := mustCreate(t, e, SessionConfig{})
			res, err := s.Chat(ctx, "first task")
			wantTools, wantReq, wantSummary := int32(2), int32(3), int32(0)
			switch scenario {
			case "one-batch":
				wantTools, wantReq = 1, 2
			case "recover":
				wantReq, wantSummary = 4, 1
			case "failed-summary":
				wantSummary = 1
			}
			if err != nil || tools.Load() != wantTools || summaries.Load() != wantSummary || requests.Load() != wantReq || res.Usage.Calls != int64(wantReq+wantSummary) {
				t.Fatal(err, res.Reason, tools.Load(), requests.Load(), summaries.Load(), res.Usage.Calls)
			}
			if scenario == "recover" || scenario == "short" {
				if res.State != "Succeeded" || res.Compaction != nil || res.CompactionInfo != nil || scenario == "recover" && res.Text != "recovered" {
					t.Fatal(res.State, res.Reason, res.Text)
				}
			} else if res.State != "Failed" || !strings.Contains(res.Reason, core.ErrContextOverflow.Error()) {
				t.Fatal("failed to protect overflow", res.State, res.Reason)
			}
		})
	}
}
