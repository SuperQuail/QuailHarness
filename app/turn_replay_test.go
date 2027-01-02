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

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestAppTurnReplay(t *testing.T) {
	const evidence = "only the earlier steps are verified"
	const window = 10_000
	for _, scenario := range []string{"restart", "fork", "edit", "model", "policy", "covered", "no-space", "delete", "failed"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := integrationContext(t)
			var calls, summaries, tools, attached atomic.Int32
			reg := turnCompactionTools(t, func(context.Context, json.RawMessage) (json.RawMessage, error) {
				tools.Add(1)
				return raw(strings.Repeat("evidence ", 300)), nil
			})
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				if isSummary(req) {
					if summaries.Add(1) == 1 {
						return core.Reply{Text: evidence + strings.Repeat("界", 300)}, nil
					}
					return core.Reply{Text: "formal summary"}, nil
				}
				step := calls.Add(1)
				switch step {
				case 1, 2:
					return core.Reply{Calls: []core.ProposedCall{turnCompactionCall(int(step))}}, nil
				case 3:
					return core.Reply{}, core.ErrContextOverflow
				case 4:
					if !bytes.Contains(raw(req.Messages), []byte(evidence)) {
						return core.Reply{}, errors.New("no installed stage")
					}
					if scenario == "failed" {
						return core.Reply{}, core.ErrInvalid
					}
					return core.Reply{Text: "committed"}, nil
				}
				if bytes.Contains(raw(req.Instructions), []byte(evidence)) || core.EstimateContextTokens(req) > window {
					return core.Reply{}, errors.New("unsafe instruction or context")
				}
				seen := 0
				for _, m := range req.Messages {
					if strings.Contains(m.Text, evidence) {
						if m.Role != "assistant" || !strings.HasPrefix(m.Text, priorTurnLabel) || len(m.Parts) != 0 || m.RunID != "" || m.ID != "" {
							return core.Reply{}, errors.New("handoff changed an authoritative message")
						}
						seen++
					}
				}
				want := scenario == "restart" && step <= 6
				if seen > 1 || (seen == 1) != want {
					return core.Reply{}, fmt.Errorf("dispatch %d: saw %d handoffs, expected reuse=%t", step, seen, want)
				}
				if want {
					attached.Add(1)
					if step == 5 {
						return core.Reply{Calls: []core.ProposedCall{turnCompactionCall(3)}}, nil
					}
				}
				return core.Reply{Text: "next answer"}, nil
			})
			cfg := Config{Model: model, ModelID: "first", Models: ModelMap{"second": model}, Tools: reg, ContextWindow: window}
			if scenario == "restart" || scenario == "delete" {
				cfg.DataDir = t.TempDir()
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{Scope: "work"})
			res, err := s.Chat(ctx, "investigate")
			if err != nil || (res.State == "Succeeded") != (scenario != "failed") || summaries.Load() != 1 || tools.Load() != 2 || calls.Load() != 4 {
				t.Fatal("source task", err, res.State, res.Reason, summaries.Load(), tools.Load(), calls.Load())
			}
			h, err := read[turnHandoff](ctx, e, turnHandoffBucket, s.ID)
			if scenario == "failed" {
				if !errors.Is(err, core.ErrNotFound) {
					t.Fatal("failed task published a handoff")
				}
			} else if err != nil || h.Binding == "" || !strings.Contains(h.Text, evidence) {
				t.Fatal("missing stage beside the committed turn", err)
			}
			page, err := s.Messages(ctx, Page{})
			if err != nil || bytes.Contains(raw(page.Items), []byte(evidence)) {
				t.Fatal("polluted source transcript", err)
			}
			input := "next"
			sid := s.ID
			switch scenario {
			case "restart":
				if err = e.Close(); err != nil {
					t.Fatal(err)
				}
				e = mustOpen(t, cfg)
			case "fork":
				fork, er := s.Fork(ctx, page.Items[1].ForkPoint)
				if er != nil {
					t.Fatal(er)
				}
				sid = fork.ID
			case "edit":
				_, err = e.EditMessage(ctx, sid, page.Items[0].ID, "revised", Expect(page.Items[0].ForkPoint.MessageVersion))
			case "model":
				_, err = s.SetOptions(ctx, SessionConfig{ModelID: "second", Mode: core.ReadOnly, Toolset: toolset.None()}, Expect(s.Version))
			case "policy":
				_, err = e.Policy().Set(ctx, s.Scope, core.ReadOnly)
			case "covered":
				_, err = e.Context().Compact(ctx, sid, Expect(s.Version))
			case "no-space":
				input = strings.Repeat("界", 8200)
			case "delete":
				if _, err = e.Sessions().Delete(ctx, sid, Expect(s.Version)); err != nil {
					t.Fatal(err)
				}
				if _, err = read[turnHandoff](ctx, e, turnHandoffBucket, sid); !errors.Is(err, core.ErrNotFound) {
					t.Fatal("deleted session retained a handoff")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s, err = e.Sessions().Get(ctx, sid)
			if err != nil {
				t.Fatal(err)
			}
			before := summaries.Load()
			res, err = s.Chat(ctx, input)
			if err != nil || res.Text != "next answer" || summaries.Load() != before {
				t.Fatal("next task", err, res.State, res.Reason, summaries.Load(), before)
			}
			if _, err = read[turnHandoff](ctx, e, turnHandoffBucket, sid); !errors.Is(err, core.ErrNotFound) {
				t.Fatal("old handoff not expired")
			}
			if scenario == "restart" {
				if res.Usage.Calls != 2 || attached.Load() != 2 || tools.Load() != 3 {
					t.Fatal("unstable replay", res.Usage.Calls, attached.Load(), tools.Load())
				}
				short, err := s.Chat(ctx, "one more")
				if err != nil || short.Text != "next answer" || short.Usage.Calls != 1 || summaries.Load() != 1 {
					t.Fatal("short task repeated replay or summary", err, short.Reason, short.Usage.Calls)
				}
				page, err = s.Messages(ctx, Page{})
				if err != nil || len(page.Items) != 6 || bytes.Contains(raw(page.Items), []byte(evidence)) {
					t.Fatal("polluted later transcript", err, len(page.Items))
				}
				t.Logf("1 source summary, %d model calls, %d tools, %d formal messages", calls.Load(), tools.Load(), len(page.Items))
			}
		})
	}
}
