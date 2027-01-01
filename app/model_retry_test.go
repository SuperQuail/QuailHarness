package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func checkModelRetries(t *testing.T, e *Engine, run Run, task, instance string, attempts ...int) {
	t.Helper()
	trace, err := e.Events().Trace(t.Context(), run.ID, Page{})
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for i, ev := range trace.Items {
		if ev.Kind != "model.retrying" {
			continue
		}
		if i == 0 || !ev.Persistent || ev.RunID != run.ID || ev.TaskID != task || ev.InstanceID != instance || ev.TurnID == "" ||
			trace.Items[i-1].Kind != "model.completed" || trace.Items[i-1].TurnID != ev.TurnID {
			t.Fatal("retry not bound to the failed turn", ev)
		}
		var data map[string]int
		if json.Unmarshal(ev.Data, &data) != nil || len(data) != 2 || data["limit"] != 5 {
			t.Fatal("unexpected retry payload", string(ev.Data))
		}
		got = append(got, data["attempt"])
	}
	if !slices.Equal(got, attempts) {
		t.Fatalf("retry attempts = %v, want %v", got, attempts)
	}
}

func TestModelRetryClassification(t *testing.T) {
	const provider = "model provider returned an error"
	for _, err := range []error{
		errors.New(provider), errors.New(provider + ": server_error"), errors.New(provider + ": timeout"),
		errors.New(provider + ": rate_limit"), errors.New(provider + ": overloaded"),
		errors.New("model provider HTTP 408"), errors.New("gateway HTTP 429: private"), errors.New("HTTP 500"), errors.New("model provider HTTP 599"),
		errors.New("model transport: read tcp 127.0.0.1: connection reset by peer"), errors.New("gateway transport failed"),
		errors.New("model provider returned a streaming error"), fmt.Errorf("%w: incomplete gateway stream", core.ErrInvalid),
		fmt.Errorf("model transport: %w", io.ErrUnexpectedEOF), context.DeadlineExceeded, core.ErrReasoningIdle,
	} {
		if !modelRetryable(err) {
			t.Errorf("temporary model error rejected: %v", err)
		}
	}
	for _, err := range []error{
		nil, context.Canceled, errUnknown, core.ErrUnknown, core.ErrOutcomeUnknown, core.ErrContextOverflow, core.ErrBudgetExceeded,
		core.ErrDenied, core.ErrInvalid, core.ErrLimit, core.ErrUnsupported, core.ErrQueueTimeout, errors.New("unknown"),
		errors.New(provider + ": quota"), errors.New(provider + ": permission"), errors.New(provider + ": authentication"),
		errors.New(provider + ": model_not_found"), errors.New(provider + ": invalid_request"), errors.New(provider + ": context_length"),
		errors.New(provider + ": other"), errors.New(provider + ": timeout: private"), errors.New("model provider HTTP 400: HTTP 503"),
		errors.New("model provider HTTP 401"), errors.New("gateway HTTP 403"), errors.New("model provider HTTP 5030"),
		errors.New("model transport: x509: certificate signed by unknown authority"), errors.New("model transport: lookup host: no such host"),
		fmt.Errorf("%w: incomplete message history", core.ErrInvalid), errors.Join(core.ErrOutcomeUnknown, io.ErrUnexpectedEOF),
	} {
		if modelRetryable(err) {
			t.Errorf("terminal error retried: %v", err)
		}
	}
}

func TestModelRetryExhaustionAcrossRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := integrationContext(t)
		const reason = "model provider returned an error"
		var calls atomic.Int32
		start := time.Now()
		cfg := Config{Store: NewMemoryStore(), Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			n := calls.Add(1)
			if time.Since(start) != time.Duration(n-1)*time.Second || len(req.Messages) != 1 || req.Messages[0].Text != "request" {
				t.Error("wrong delay or repeated input", n, time.Since(start), req.Messages)
			}
			return core.Reply{Usage: costUsage(3, 2, 7)}, errors.New(reason)
		})}
		e := mustOpen(t, cfg)
		s := mustCreate(t, e, SessionConfig{})
		run, err := s.Send(ctx, "request")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(4500 * time.Millisecond)
		f, err := read[executionFrame](ctx, e, "frames", run.TaskID)
		if err != nil || calls.Load() != 5 || f.ModelRetry == nil || f.ModelRetry.Attempt != 5 || f.InFlight || f.Dispatch != nil || f.Failure != "" {
			t.Fatal("retry not checkpointed after settlement", f, err, calls.Load())
		}
		if result, err := e.Runs().Result(ctx, run.ID); err != nil || result.State != "Running" || result.Reason != "" || result.Usage.Calls != 5 {
			t.Fatal(result, err)
		}
		if _, failed, _, err := s.DisplayConversation(ctx); err != nil || len(failed) != 0 {
			t.Fatal("premature failure", failed, err)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		e = mustOpen(t, cfg)
		res, err := e.Runs().Wait(ctx, run.ID)
		if err != nil || res.State != "Failed" || res.Reason != reason || calls.Load() != 6 || res.Usage.Calls != 6 ||
			number(res.Usage.CostMicroUSD) != 42 || number(res.Usage.InputTokens) != 18 || number(res.Usage.OutputTokens) != 12 {
			t.Fatal(res, err, calls.Load())
		}
		checkModelRetries(t, e, run, run.TaskID, "", 1, 2, 3, 4, 5)
		r, err := read[runRow](ctx, e, "runs", run.ID)
		if err != nil || r.ModelResponded || r.Reserved != (usageHold{}) {
			t.Fatal(r, err)
		}
		bills, err := e.UsageRecords(ctx, run.ID, Page{})
		if err != nil || len(bills.Items) != 6 {
			t.Fatal(bills, err)
		}
		for _, bill := range bills.Items {
			turn := strings.TrimPrefix(bill.ID, "usage/")
			snap, err := e.Context().Snapshot(ctx, turn)
			if err != nil || snap.TurnID != turn || bill.RunID != run.ID || bill.TaskID != run.TaskID || bill.Outcome != "failed" ||
				bill.RequestID != "request/"+turn || bill.DispatchID != "dispatch/"+turn || bill.ReservationID != "reservation/"+turn || number(bill.CostMicroUSD) != 7 {
				t.Fatal("invalid physical dispatch receipt", bill, err)
			}
		}
	})
}

func TestModelRetryCancelAndBudget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget Budget
		steps  int
		calls  int64
	}{
		{"cancel", Budget{}, 0, 1},
		{"tighten", Budget{}, 0, 1},
		{"calls", Budget{Calls: 2}, 0, 2},
		{"cost", Budget{MicroUSD: 10}, 0, 2},
		{"deadline", Budget{Seconds: 1}, 0, 1},
		{"steps", Budget{}, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := integrationContext(t)
				var calls atomic.Int64
				model := costTestModel{
					estimate: func(context.Context, core.Request) (core.Usage, error) { return costUsage(2, 1, 6), nil },
					ModelFunc: func(context.Context, core.Request) (core.Reply, error) {
						calls.Add(1)
						return core.Reply{Usage: costUsage(2, 1, 4)}, errors.New("model provider HTTP 503")
					},
				}
				e := mustOpen(t, Config{Model: model, MaxSteps: tc.steps})
				s := mustCreate(t, e, SessionConfig{Budget: tc.budget})
				start := time.Now()
				run, err := s.Send(ctx, "limited")
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				want := "Failed"
				switch tc.name {
				case "cancel":
					checkModelRetries(t, e, run, run.TaskID, "", 1)
					_, err = e.Runs().Cancel(ctx, run.ID, "stop", Expect(run.Version))
					want = "Cancelled"
				case "tighten":
					_, err = e.Usage().SetBudget(ctx, run.ID, Budget{Calls: 1}, Expect(run.Version))
				}
				if err != nil {
					t.Fatal(err)
				}
				res, err := e.Runs().Wait(ctx, run.ID)
				if err != nil || res.State != want || res.Usage.Calls != tc.calls || calls.Load() != tc.calls || number(res.Usage.CostMicroUSD) != 4*tc.calls {
					t.Fatal(res, err, calls.Load())
				}
				if tc.name == "cancel" && time.Since(start) != 0 {
					t.Fatal("cancellation waited for the retry timer")
				}
				if tc.name == "cost" && res.Reason != core.ErrBudgetExceeded.Error() {
					t.Fatal("retry bypassed the next reservation", res)
				}
				if bills, err := e.UsageRecords(ctx, run.ID, Page{}); err != nil || int64(len(bills.Items)) != tc.calls {
					t.Fatal(bills, err)
				}
			})
		})
	}
}

func TestModelRetryRespectsNewRequest(t *testing.T) {
	for _, action := range []string{"switch", "append"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := integrationContext(t)
				var calls atomic.Int32
				model := func(id string) core.ModelFunc {
					return func(_ context.Context, req core.Request) (core.Reply, error) {
						n := calls.Add(1)
						if n > 1 && (action == "switch" && id != "B" || action == "append" && (len(req.Messages) != 2 || req.Messages[1].Text != "correction")) {
							t.Error("stale retry", id, req.Messages)
						}
						if n < 3 {
							return core.Reply{}, errors.New("model provider returned an error: overloaded")
						}
						return core.Reply{Text: "ok"}, nil
					}
				}
				e := mustOpen(t, Config{ModelID: "A", Model: model("A"), Models: ModelMap{"B": model("B")}})
				s := mustCreate(t, e, SessionConfig{Scope: "local"})
				run, err := s.Send(ctx, "initial")
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if calls.Load() != 1 {
					t.Fatal("expected first retry delay", calls.Load())
				}
				if action == "switch" {
					if _, err := s.SetRunModel(ctx, RunModelOptions{RunID: run.ID, ModelID: "B"}, Expect(s.Version)); err != nil {
						t.Fatal(err)
					}
				} else if _, err := e.Runs().Append(ctx, run.ID, "correction", Expect(run.Version)); err != nil {
					t.Fatal(err)
				}
				result, err := e.Runs().Wait(ctx, run.ID)
				if err != nil || result.State != "Succeeded" || result.Text != "ok" || result.Usage.Calls != 3 || calls.Load() != 3 {
					t.Fatal(result, err, calls.Load())
				}
				checkModelRetries(t, e, run, run.TaskID, "", 1, 1)
			})
		})
	}
}

func TestModelRetryChild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := integrationContext(t)
		parent := make(agentTestModel)
		var calls atomic.Int32
		model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
			if !isChildRequest(req) {
				return parent.generate(ctx, req)
			}
			if calls.Add(1) == 1 {
				return core.Reply{Usage: costUsage(2, 1, 3)}, context.DeadlineExceeded
			}
			return core.Reply{Text: "child answer", Usage: costUsage(3, 1, 4)}, nil
		})
		e := mustOpen(t, Config{Model: model, Toolset: toolset.Only("agent_spawn")})
		run, first := startAgentRun(t, ctx, e, parent)
		child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "child", Budget: Budget{Calls: 2}})
		if err != nil {
			t.Fatal(err)
		}
		results, err := e.Agents().WaitAll(ctx, []string{child.ID})
		if err != nil || len(results) != 1 || results[0].State != "Succeeded" || results[0].Consumed.Calls != 2 || number(results[0].Consumed.CostMicroUSD) != 7 {
			t.Fatal(results, err)
		}
		checkModelRetries(t, e, run, child.TaskID, child.ID, 1)
		r, err := read[runRow](ctx, e, "runs", run.ID)
		if err != nil || r.ModelResponded || r.Result.Usage.Calls != 3 {
			t.Fatal("child changed main response marker or lost usage", r, err)
		}
		finishAgentRun(t, ctx, e, parent, run, first, "child answer", "Succeeded")
	})
}

func TestModelRetryReusesToolResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := integrationContext(t)
		var tools, calls atomic.Int32
		reg := appStepRegistry(t, func(context.Context, int) (json.RawMessage, error) {
			tools.Add(1)
			return raw("saved"), nil
		})
		model := streamStub(func(_ context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
			step := calls.Add(1)
			if step <= 6 && len(req.Messages) != 1 || step > 6 && (len(req.Messages) != 3 || req.Messages[2].Role != "tool" || req.Messages[2].Text != `"saved"`) {
				t.Error("lost receipt or duplicated history", step, req.Messages)
			}
			reply := core.Reply{Usage: costUsage(2, 1, 3)}
			switch step {
			case 1, 2, 3, 4, 5:
				return reply, errors.New("model provider returned an error")
			case 6:
				reply.Calls = []core.ProposedCall{callForTest("one", "tick", `{}`)}
			case 7:
				if err := emit(core.Delta{Kind: "tool_args", Text: "partial"}); err != nil {
					return reply, err
				}
				reply.Calls = []core.ProposedCall{callForTest("unaccepted", "tick", `{}`)}
				return reply, io.ErrUnexpectedEOF
			default:
				reply.Text = "done"
			}
			return reply, nil
		})
		e := mustOpen(t, Config{Model: model, Tools: reg})
		s := mustCreate(t, e, SessionConfig{})
		run, err := s.Send(ctx, "tick once")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(5500 * time.Millisecond)
		r, err := read[runRow](ctx, e, "runs", run.ID)
		if err != nil || !r.ModelResponded || r.State != "Running" || calls.Load() != 7 || tools.Load() != 1 {
			t.Fatal(r, err, calls.Load(), tools.Load())
		}
		result, err := e.Runs().Wait(ctx, run.ID)
		if err != nil || result.State != "Succeeded" || result.Text != "done" || result.Usage.Calls != 8 || number(result.Usage.CostMicroUSD) != 24 ||
			calls.Load() != 8 || tools.Load() != 1 || len(bucketRows[callRow](t, e, "tool_calls")) != 1 {
			t.Fatal(result, err, calls.Load(), tools.Load())
		}
		checkModelRetries(t, e, run, run.TaskID, "", 1, 2, 3, 4, 5, 1)
		messages, err := s.Messages(ctx, Page{})
		if err != nil || len(messages.Items) != 2 || messages.Items[0].Text != "tick once" || messages.Items[1].Text != "done" {
			t.Fatal(messages, err)
		}
	})
}
