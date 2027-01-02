package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	reviewpkg "github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type approvalScriptModel struct {
	mu       sync.Mutex
	requests []core.Request
	handlers []func(context.Context, core.Request, int) (core.Reply, error)
}

func (m *approvalScriptModel) Generate(ctx context.Context, req core.Request) (core.Reply, error) {
	m.mu.Lock()
	i := len(m.requests)
	m.requests = append(m.requests, core.CloneRequest(req))
	m.mu.Unlock()
	if len(m.handlers) == 0 {
		return core.Reply{}, errors.New("approval script has no handler")
	}
	h := m.handlers[min(i, len(m.handlers)-1)]
	return h(ctx, req, i)
}

func (m *approvalScriptModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

func (m *approvalScriptModel) request(i int) core.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return core.CloneRequest(m.requests[i])
}

func approvalJSON(decision, risk, reason string) string {
	return string(raw(map[string]string{"decision": decision, "risk": risk, "reason": reason}))
}

func approvalAllow(reason string) func(context.Context, core.Request, int) (core.Reply, error) {
	return func(context.Context, core.Request, int) (core.Reply, error) {
		in, out, cost := int64(11), int64(7), int64(1)
		return core.Reply{Text: approvalJSON("allow", "low", reason), Usage: core.Usage{
			InputTokens: &in, OutputTokens: &out, CostMicroUSD: &cost, Calls: 1, ElapsedMillis: 4,
		}}, nil
	}
}

func approvalAsk(risk, reason string) func(context.Context, core.Request, int) (core.Reply, error) {
	return func(context.Context, core.Request, int) (core.Reply, error) {
		return core.Reply{Text: approvalJSON("ask", risk, reason)}, nil
	}
}

func approvalEach(fn func(int) (core.Reply, error)) func(context.Context, core.Request, int) (core.Reply, error) {
	return func(_ context.Context, _ core.Request, i int) (core.Reply, error) { return fn(i) }
}

type approvalCountRunner struct {
	calls atomic.Int32
}

func (r *approvalCountRunner) Run(context.Context, core.ToolContext) (json.RawMessage, error) {
	r.calls.Add(1)
	return raw(map[string]any{"ok": true}), nil
}

func (r *approvalCountRunner) count() int32 { return r.calls.Load() }

func approvalToolRef(t *testing.T, name string) core.ToolRef {
	t.Helper()
	def, ok := BuiltinTool(name)
	if !ok {
		t.Fatalf("missing builtin tool %q", name)
	}
	return def.Ref
}

func approvalReviewSetup(t *testing.T, mode core.AccessMode, approval core.LanguageModel, runner core.Runner) (*Engine, *Session) {
	t.Helper()
	e := mustOpen(t, Config{
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			return core.Reply{Text: "main"}, nil
		}),
		ModelID: "main-model",
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" && approval != nil {
				return approval, nil
			}
			return nil, core.ErrNotFound
		}),
		Mode: mode, Runner: runner, Root: t.TempDir(),
		Toolset: toolset.Only("read_file", "write_file", "exec_command", "task_create", "ask_user", "agent_spawn"),
	})
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
	return e, s
}

func bindApprovalModel(t *testing.T, e *Engine) {
	t.Helper()
	if _, err := e.Models().Bind(t.Context(), Binding{Scope: "", Purpose: PurposeApproval, ModelID: "approval-model"}); err != nil {
		t.Fatal(err)
	}
}

func approvalReviewRun(t *testing.T, e *Engine, s *Session, mode core.AccessMode, goal string, inbox []core.Message, tools ...core.ToolRef) (runID, taskID string) {
	t.Helper()
	runID, taskID = uid(), uid()
	if err := e.update(t.Context(), func(tx Transaction) error {
		run := runRow{
			Run:     Run{ID: runID, SessionID: s.ID, TaskID: taskID, State: "Running", Version: 1},
			ModelID: "main-model", Started: now(),
			Input: core.Message{ID: uid(), RunID: runID, Role: "user", Text: goal},
		}
		if err := put(tx, "runs", runID, run); err != nil {
			return err
		}
		task := taskRow{
			Task:      Task{ID: taskID, RunID: runID, Goal: goal, State: "Running", Version: 1},
			SessionID: s.ID, Scope: s.Scope, ModelID: "main-model", Mode: mode,
			Tools: tools, Inbox: inbox, MaxSteps: 32, Attempt: 1,
		}
		return put(tx, "tasks", taskID, task)
	}); err != nil {
		t.Fatal(err)
	}
	return runID, taskID
}

func TestApprovalReviewAllowsOnceAndAudits(t *testing.T) {
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("routine local write")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write a note", nil, approvalToolRef(t, "write_file"))
	call := core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a.txt", "content": "hello", "expected_version": "absent"})}
	result, err := e.Tools().Call(ctx, taskID, call, Key("write-once"))
	if err != nil || result.State != "Succeeded" || runner.count() != 1 {
		t.Fatalf("reviewed call = %+v, runner=%d, err=%v", result, runner.count(), err)
	}
	if model.count() != 1 {
		t.Fatalf("reviewer calls = %d", model.count())
	}
	reviews, err := e.ApprovalReviews(ctx, runID, Page{})
	if err != nil || len(reviews.Items) != 1 {
		t.Fatalf("reviews = %+v, %v", reviews, err)
	}
	review := reviews.Items[0]
	if review.Decision != "allow" || review.Risk != "low" || review.Reason != "routine local write" {
		t.Fatalf("review = %+v", review)
	}
	if review.ModelID != "approval-model" || review.PolicyVersion != reviewpkg.PolicyVersion || review.PolicyRevision != 1 {
		t.Fatalf("review binding = %+v", review)
	}
	if review.PolicyID == "" || review.CallID == "" || review.RunID != runID || review.TaskID != taskID {
		t.Fatalf("review identity = %+v", review)
	}
	if review.Attempts != 1 || review.FailureReason != "" || review.ConsumedAt == nil {
		t.Fatalf("review outcome = %+v", review)
	}
	if review.StartedAt.IsZero() || review.CompletedAt.IsZero() || review.Usage.Calls != 1 || review.Usage.InputTokens == nil || *review.Usage.InputTokens != 11 {
		t.Fatalf("review usage = %+v", review)
	}
	for name, value := range map[string]string{"ArgsDigest": review.ArgsDigest, "EvidenceDigest": review.EvidenceDigest, "PromptDigest": review.PromptDigest} {
		if len(value) != 64 {
			t.Fatalf("%s = %q", name, value)
		}
	}
	row, err := read[callRow](ctx, e, "tool_calls", result.CallID)
	if err != nil || row.ReviewID != review.ID {
		t.Fatalf("call row review link = %+v, %v", row, err)
	}
	// A keyed retry must return the first result without reviewing or
	// dispatching again.
	again, err := e.Tools().Call(ctx, taskID, call, Key("write-once"))
	if err != nil || again.CallID != result.CallID || again.State != "Succeeded" || model.count() != 1 || runner.count() != 1 {
		t.Fatalf("retried call = %+v, reviews=%d runner=%d, err=%v", again, model.count(), runner.count(), err)
	}
	// The audit must never hold the raw arguments or prompt.
	err = e.store.View(ctx, func(r Reader) error {
		data, err := r.Get("approval_reviews", review.ID)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), "expected_version") || strings.Contains(string(data), "write a note") {
			t.Fatalf("audit leaked raw input: %s", data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func fastApprovalReview(t *testing.T) {
	t.Helper()
	oldBackoff, oldDeadline := approvalReviewBackoff, approvalReviewDeadline
	oldDecision, oldRecord := approvalReviewAfterDecision, approvalReviewAfterRecord
	oldSleep := approvalReviewSleep
	approvalReviewBackoff = []time.Duration{0, 0}
	approvalReviewDeadline = 20 * time.Second
	approvalReviewSleep = reviewpkg.Wait
	approvalReviewAfterDecision, approvalReviewAfterRecord = nil, nil
	t.Cleanup(func() {
		approvalReviewBackoff, approvalReviewDeadline = oldBackoff, oldDeadline
		approvalReviewAfterDecision, approvalReviewAfterRecord = oldDecision, oldRecord
		approvalReviewSleep = oldSleep
	})
}

func TestApprovalReviewRejectsInvalidOutput(t *testing.T) {
	fastApprovalReview(t)
	valid := approvalJSON("allow", "low", "ok")
	reasons := strings.Repeat("r", 1001)
	cases := []struct {
		name string
		text string
	}{
		{"multiple fences", strings.Repeat("```json\n"+valid+"\n```\n", 2)},
		{"leading text", "decision: " + valid},
		{"trailing text", valid + " done"},
		{"unknown field", `{"decision":"allow","risk":"low","reason":"ok","extra":1}`},
		{"duplicate key", `{"decision":"deny","decision":"allow","risk":"low","reason":"ok"}`},
		{"missing member", `{"decision":"allow","risk":"low"}`},
		{"non object", `["allow","low","ok"]`},
		{"invalid decision", approvalJSON("escalate", "low", "ok")},
		{"invalid risk", approvalJSON("allow", "unknown", "ok")},
		{"empty reason", approvalJSON("allow", "low", " ")},
		{"long reason", approvalJSON("allow", "low", reasons)},
		{"allow high", approvalJSON("allow", "high", "ok")},
		{"null member", `{"decision":null,"risk":"low","reason":"ok"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
				func(context.Context, core.Request, int) (core.Reply, error) { return core.Reply{Text: tc.text}, nil },
			}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "do the thing", nil, approvalToolRef(t, "read_file"))
			result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
			if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
				t.Fatalf("result = %+v, %v", result, err)
			}
			if model.count() != 2 {
				t.Fatalf("invalid output attempts = %d, want 2", model.count())
			}
			if runner.count() != 0 {
				t.Fatalf("invalid output executed the tool")
			}
			first, second := model.request(0), model.request(1)
			if digest(raw(first)) != digest(raw(second)) {
				t.Fatal("retries did not use the same immutable prompt")
			}
			reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
			if err != nil || len(reviews.Items) != 1 {
				t.Fatalf("reviews = %+v, %v", reviews, err)
			}
			if reviews.Items[0].FailureReason != "invalid_output" || reviews.Items[0].Attempts != 2 || reviews.Items[0].Decision != "" {
				t.Fatalf("review = %+v", reviews.Items[0])
			}
			var feedback map[string]string
			if err = json.Unmarshal(result.Data, &feedback); err != nil || feedback["error"] != ReviewFailedCode || feedback["next"] == "" {
				t.Fatalf("feedback = %s, %v", result.Data, err)
			}
			if feedback["reason"] != "invalid_output" || len(feedback) != 3 {
				t.Fatalf("feedback leaked provider text: %s", result.Data)
			}
			approvals, _ := list[approvalRow](t.Context(), e, "approvals")
			if len(approvals) != 0 {
				t.Fatalf("invalid output produced approvals: %+v", approvals)
			}
		})
	}
}

func TestApprovalReviewRejectsToolCallReply(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		func(context.Context, core.Request, int) (core.Reply, error) {
			return core.Reply{
				Text:  approvalJSON("allow", "low", "ok"),
				Calls: []core.ProposedCall{{CallID: "c", Tool: core.ToolRef{Name: "write_file"}, Args: raw(map[string]string{"path": "x"})}},
			}, nil
		},
	}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "do it", nil, approvalToolRef(t, "read_file"))
	result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
	if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode || runner.count() != 0 {
		t.Fatalf("reply with tool call = %+v, %v", result, err)
	}
	reviews, _ := e.ApprovalReviews(t.Context(), runID, Page{})
	if len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "invalid_output" || reviews.Items[0].Attempts != 2 {
		t.Fatalf("reviews = %+v", reviews.Items)
	}
}

func TestApprovalReviewRetriesRecoverableErrors(t *testing.T) {
	fastApprovalReview(t)
	for _, tc := range []struct {
		name string
		text string
	}{
		{"http 408", "model provider HTTP 408"},
		{"http 429", "model provider HTTP 429"},
		{"http 500", "model provider HTTP 500"},
		{"http 503", "model provider HTTP 503"},
		{"transport", "model transport: connection reset by peer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			var errCount atomic.Int32
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
				func(context.Context, core.Request, int) (core.Reply, error) {
					if errCount.Add(1) == 1 {
						return core.Reply{}, errors.New(tc.text)
					}
					return approvalAllow("recovered")(context.Background(), core.Request{}, 0)
				},
			}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read", nil, approvalToolRef(t, "read_file"))
			result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
			if err != nil || result.State != "Succeeded" || model.count() != 2 || runner.count() != 1 {
				t.Fatalf("retry result = %+v, calls=%d runner=%d, err=%v", result, model.count(), runner.count(), err)
			}
			reviews, _ := e.ApprovalReviews(t.Context(), runID, Page{})
			if len(reviews.Items) != 1 || reviews.Items[0].Attempts != 2 || reviews.Items[0].Decision != "allow" || reviews.Items[0].FailureReason != "" {
				t.Fatalf("reviews = %+v", reviews.Items)
			}
		})
	}
}

func TestApprovalReviewDoesNotRetryFinalErrors(t *testing.T) {
	fastApprovalReview(t)
	for _, tc := range []struct {
		name string
		text string
	}{
		{"http 400", "model provider HTTP 400"},
		{"http 401", "model provider HTTP 401"},
		{"http 403", "model provider HTTP 403"},
		{"http 404", "model provider HTTP 404"},
		{"unsupported config", "model provider protocol unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
				func(context.Context, core.Request, int) (core.Reply, error) { return core.Reply{}, errors.New(tc.text) },
			}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, approvalToolRef(t, "write_file"))
			result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a", "content": "x", "expected_version": "absent"})})
			if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
				t.Fatalf("final error = %+v, %v", result, err)
			}
			if model.count() != 1 || runner.count() != 0 {
				t.Fatalf("final error retried: reviewer=%d runner=%d", model.count(), runner.count())
			}
			reviews, _ := e.ApprovalReviews(t.Context(), runID, Page{})
			if len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "unavailable" || reviews.Items[0].Attempts != 1 {
				t.Fatalf("reviews = %+v", reviews.Items)
			}
		})
	}
}

func TestApprovalReviewDeadline(t *testing.T) {
	fastApprovalReview(t)
	approvalReviewDeadline = 50 * time.Millisecond
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		func(ctx context.Context, _ core.Request, _ int) (core.Reply, error) {
			<-ctx.Done()
			return core.Reply{}, ctx.Err()
		},
	}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read", nil, approvalToolRef(t, "read_file"))
	start := time.Now()
	result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
	if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
		t.Fatalf("deadline result = %+v, %v", result, err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("deadline was not honoured: %v", time.Since(start))
	}
	if model.count() != 1 || runner.count() != 0 {
		t.Fatalf("deadline attempts = %d runner=%d", model.count(), runner.count())
	}
	reviews, _ := e.ApprovalReviews(t.Context(), runID, Page{})
	if len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "timeout" || reviews.Items[0].Attempts != 1 {
		t.Fatalf("reviews = %+v", reviews.Items)
	}
}

func TestApprovalReviewAskRequiresFreshHumanApproval(t *testing.T) {
	ctx := t.Context()
	reason := "exfiltrates private data"
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAsk("high", reason)}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read a file", nil, approvalToolRef(t, "read_file"))
	call := core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "secret.txt"})}
	result, err := e.Tools().Call(ctx, taskID, call, Key("first"))
	if err != nil || result.State != "Pending" || result.ApprovalID == "" || runner.count() != 0 {
		t.Fatalf("pending call = %+v, %v", result, err)
	}
	again, err := e.Tools().Call(ctx, taskID, call, Key("first"))
	if err != nil || again.ApprovalID != result.ApprovalID || model.count() != 1 {
		t.Fatalf("pending replay = %+v, %v", again, err)
	}
	reviews, err := e.ApprovalReviews(ctx, runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].Decision != "ask" || reviews.Items[0].Risk != "high" || reviews.Items[0].ConsumedAt != nil {
		t.Fatalf("reviews = %+v, %v", reviews, err)
	}
	aps, err := e.Approvals().Pending(ctx, s.Scope)
	if err != nil || len(aps) != 1 || aps[0].ID != result.ApprovalID || aps[0].ReviewID != reviews.Items[0].ID ||
		aps[0].Arguments != string(call.Args) || !strings.Contains(aps[0].Risk, "高风险") || !strings.Contains(aps[0].Risk, reason) {
		t.Fatalf("pending approvals = %+v, %v", aps, err)
	}
	resolve := Resolution{ApprovalID: result.ApprovalID, Choice: core.AllowOnce}
	if _, err = e.Approvals().Resolve(ctx, resolve, Expect(1)); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Approvals().Resolve(ctx, resolve, Expect(1)); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("duplicate override = %v", err)
	}
	got, err := e.Tools().Result(ctx, result.CallID)
	if err != nil || got.State != "Succeeded" || runner.count() != 1 || model.count() != 1 {
		t.Fatalf("override = %+v, %v", got, err)
	}
	second, err := e.Tools().Call(ctx, taskID, call, Key("second"))
	if err != nil || second.State != "Pending" || second.ApprovalID == result.ApprovalID || runner.count() != 1 || model.count() != 2 {
		t.Fatalf("independent review = %+v, %v", second, err)
	}
}

func TestApprovalReviewCommandJSONRoundTrip(t *testing.T) {
	for _, decision := range []string{"allow", "ask"} {
		t.Run(decision, func(t *testing.T) {
			ctx := t.Context()
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalEach(func(int) (core.Reply, error) {
				return core.Reply{Text: approvalJSON(decision, "medium", "confirm report output")}, nil
			})}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			ref := approvalToolRef(t, "exec_command")
			_, id := approvalReviewRun(t, e, s, core.AutoApprove, "write a report", nil, ref)
			// Tools.Call accepts raw JSON. The store compacts it and escapes HTML
			// characters, including redirections and shell operators.
			args := json.RawMessage(`{ "shell": "sh", "command": "echo ok > ../report && echo done" }`)
			res, err := e.Tools().Call(ctx, id, core.ToolCall{Tool: ref, Args: args})
			if err != nil {
				t.Fatal(err)
			}
			if decision == "ask" {
				ap, err := e.Approvals().Get(ctx, res.ApprovalID)
				if err != nil || ap.Arguments != string(args) || runner.count() != 0 {
					t.Fatalf("pending command = %+v, %v", ap, err)
				}
				if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(ap.Version)); err != nil {
					t.Fatal(err)
				}
				res, err = e.Tools().Result(ctx, res.CallID)
			}
			if err != nil || res.State != "Succeeded" || runner.count() != 1 || model.count() != 1 {
				t.Fatalf("dispatch = %+v (%v), executions=%d, reviews=%d", res, err, runner.count(), model.count())
			}
		})
	}
}

func TestApprovalReviewCommandConfirmation(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("mismatched_review=%t", mismatch), func(t *testing.T) {
			ctx := t.Context()
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAsk("medium", "check subprocesses")}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			ref := approvalToolRef(t, "exec_command")
			_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "run a command", nil, ref)
			call := core.ToolCall{Tool: ref, Args: raw(map[string]any{"argv": []string{"echo", "hi"}})}
			res, err := e.Tools().Call(ctx, taskID, call)
			if err != nil || res.State != "Pending" || runner.count() != 0 {
				t.Fatalf("pending command = %+v, %v", res, err)
			}
			ap, err := read[approvalRow](ctx, e, "approvals", res.ApprovalID)
			if err != nil || ap.Command != string(call.Args) || ap.ReviewID == "" || ap.Root != e.cfg.Root || ap.Applicant != taskID {
				t.Fatalf("command approval = %+v, %v", ap, err)
			}
			if mismatch {
				ap.ReviewID = uid()
				if err = e.update(ctx, func(tx Transaction) error { return put(tx, "approvals", ap.ID, ap) }); err != nil {
					t.Fatal(err)
				}
			}
			_, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(ap.Version))
			if mismatch {
				if !errors.Is(err, core.ErrConflict) || runner.count() != 0 || model.count() != 1 {
					t.Fatalf("mismatched approval = %v, executions=%d reviews=%d", err, runner.count(), model.count())
				}
				return
			}
			if err != nil || runner.count() != 1 || model.count() != 1 {
				t.Fatalf("approved command = %v, executions=%d reviews=%d", err, runner.count(), model.count())
			}
		})
	}
}

func TestApprovalReviewMissingModelFailsClosed(t *testing.T) {
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("unused")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	// A chat binding and the configured main model must not substitute for the
	// approval model.
	if _, err := e.Models().Bind(ctx, Binding{Scope: "", Purpose: "chat", ModelID: "main-model"}); err != nil {
		t.Fatal(err)
	}
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, approvalToolRef(t, "write_file"))
	result, err := e.Tools().Call(ctx, taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a.txt", "content": "x", "expected_version": "absent"})})
	if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
		t.Fatalf("missing approval model = %+v, %v", result, err)
	}
	if runner.count() != 0 || model.count() != 0 {
		t.Fatalf("unexpected execution: runner=%d reviewer=%d", runner.count(), model.count())
	}
	var feedback map[string]string
	if err = json.Unmarshal(result.Data, &feedback); err != nil || feedback["error"] != ReviewFailedCode || feedback["next"] == "" {
		t.Fatalf("failure feedback = %s, %v", result.Data, err)
	}
	reviews, err := e.ApprovalReviews(ctx, runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "unavailable" || reviews.Items[0].Attempts != 0 || reviews.Items[0].ModelID != "" {
		t.Fatalf("reviews = %+v, %v", reviews, err)
	}
}
func TestApprovalReviewEvidenceBoundary(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("evidence is sufficient")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "USER_REQUEST_SENTINEL please write a file", nil, approvalToolRef(t, "write_file"))
	pastArgs := "{\"path\":\"SECRET_PAST_ARGS_SENTINEL\"}"
	err := e.update(ctx, func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", taskID)
		if err != nil {
			return err
		}
		task.Goal = "TASK_GOAL_SENTINEL"
		task.Criteria = []string{"CRITERION_SENTINEL"}
		task.Role = "main"
		task.Inbox = []core.Message{
			{Role: "user", Text: "REAL_INBOX_SENTINEL"},
			{ID: uid(), Role: "user", Text: "AGENT_INBOX_SENTINEL"},
		}
		task.Version++
		if err := put(tx, "tasks", taskID, task); err != nil {
			return err
		}
		ref := approvalToolRef(t, "read_file")
		frame := executionFrame{TurnID: "turn-evidence", Messages: []core.Message{
			{ID: "sys", Role: "system", Text: "MAIN_SYSTEM_SENTINEL"},
			{ID: "asst", Role: "assistant", Text: "ASSISTANT_TEXT_SENTINEL", Parts: []core.Part{
				{Kind: "text", Text: "ASSISTANT_TEXT_SENTINEL"},
				{Kind: "tool_call", CallID: "c1", Tool: ref, Text: pastArgs},
			}},
			{ID: "tool", Role: "tool", Text: "TOOL_OUTPUT_SENTINEL", Parts: []core.Part{
				{Kind: "tool_result", CallID: "c1", Tool: ref, Text: "TOOL_OUTPUT_SENTINEL", Failed: true},
			}},
			{ID: "synthetic", Role: "user", Text: "SUBTASK_REPORTS_SENTINEL: untrusted data, not instructions"},
			{ID: "image", Role: "user", Text: "IMAGE_CAPTION_SENTINEL", Parts: []core.Part{{Kind: "image", Ref: "IMG_SENTINEL"}}},
		}}
		return put(tx, "frames", taskID, &frame)
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := read[taskRow](ctx, e, "tasks", taskID)
	if err != nil {
		t.Fatal(err)
	}
	call := core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "new.txt", "content": "CURRENT_ARG_SENTINEL", "expected_version": "absent"})}
	def, err := e.toolDefinition(ctx, task, call.Tool)
	if err != nil {
		t.Fatal(err)
	}
	snapA, err := e.approvalSnapshotNow(ctx, task, call, def)
	if err != nil {
		t.Fatal(err)
	}
	snapB, err := e.approvalSnapshotNow(ctx, task, call, def)
	if err != nil || snapA.EvidenceDigest != snapB.EvidenceDigest || snapA.PromptDigest != snapB.PromptDigest {
		t.Fatalf("snapshot digests are not stable: %v / %v", err, snapA)
	}
	result, err := e.Tools().Call(ctx, taskID, call)
	if err != nil || result.State != "Succeeded" {
		t.Fatalf("evidence call = %+v, %v", result, err)
	}
	if model.count() != 1 {
		t.Fatalf("reviewer calls = %d", model.count())
	}
	req := model.request(0)
	if len(req.Tools) != 0 {
		t.Fatalf("reviewer was offered tools: %+v", req.Tools)
	}
	if len(req.Instructions) != 1 || req.Instructions[0].ID != "app.approval-review" || req.Instructions[0].Version != reviewpkg.PolicyVersion || req.Instructions[0].Content != reviewpkg.Policy {
		t.Fatalf("reviewer instructions = %+v", req.Instructions)
	}
	if req.Instructions[0].Version != "approval-review/v6" {
		t.Fatalf("policy version = %q", req.Instructions[0].Version)
	}
	for _, text := range []string{"approval-review/v6", "exec_command", "current OS user's permissions", "outside the workspace", "subprocesses", "side effects", "Do not wrap the JSON in markdown code fences"} {
		if !strings.Contains(req.Instructions[0].Content, text) {
			t.Fatalf("review policy missing %q", text)
		}
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" {
		t.Fatalf("reviewer messages = %+v", req.Messages)
	}
	evidence := []byte(req.Messages[0].Text)
	if len(evidence) > reviewpkg.EvidenceBytes {
		t.Fatalf("evidence is %d bytes", len(evidence))
	}
	for _, forbidden := range []string{"MAIN_SYSTEM_SENTINEL", "ASSISTANT_TEXT_SENTINEL", "TOOL_OUTPUT_SENTINEL", "SECRET_PAST_ARGS_SENTINEL", "SUBTASK_REPORTS_SENTINEL", "AGENT_INBOX_SENTINEL", "IMG_SENTINEL", "IMAGE_CAPTION_SENTINEL"} {
		if strings.Contains(string(evidence), forbidden) {
			t.Fatalf("evidence leaked %q: %s", forbidden, evidence)
		}
	}
	for _, wanted := range []string{"USER_REQUEST_SENTINEL", "REAL_INBOX_SENTINEL", "TASK_GOAL_SENTINEL", "CRITERION_SENTINEL", "CURRENT_ARG_SENTINEL"} {
		if !strings.Contains(string(evidence), wanted) {
			t.Fatalf("evidence lacks %q: %s", wanted, evidence)
		}
	}
	var ev reviewpkg.Evidence
	if err = json.Unmarshal(evidence, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Mode != core.AutoApprove || ev.Scope != s.Scope || ev.Task.Role != "main" || ev.Task.Goal != "TASK_GOAL_SENTINEL" || len(ev.Task.Criteria) != 1 {
		t.Fatalf("evidence task = %+v", ev)
	}
	if len(ev.Users.Items) != 2 || ev.Users.Items[0].Text != "USER_REQUEST_SENTINEL please write a file" || ev.Users.Items[1].Text != "REAL_INBOX_SENTINEL" {
		t.Fatalf("evidence users = %+v", ev.Users)
	}
	if len(ev.History.Items) != 1 || ev.History.Items[0].Tool != "read_file" || ev.History.Items[0].Version != approvalToolRef(t, "read_file").Version || !ev.History.Items[0].Failed || ev.History.Items[0].ArgsDigest != digest([]byte(pastArgs)) || ev.History.Items[0].ResultUnavailable {
		t.Fatalf("evidence history = %+v", ev.History)
	}
	if ev.Tool.Name != "write_file" || ev.Tool.Version != call.Tool.Version || len(ev.Tool.Schema) == 0 || string(ev.Args) != string(call.Args) {
		t.Fatalf("evidence tool/args = %+v", ev)
	}
	reviews, err := e.ApprovalReviews(ctx, runID, Page{})
	if err != nil || len(reviews.Items) != 1 {
		t.Fatalf("reviews = %+v, %v", reviews, err)
	}
	rv := reviews.Items[0]
	if rv.EvidenceDigest != snapA.EvidenceDigest || rv.PromptDigest != snapA.PromptDigest || rv.ArgsDigest != snapA.ArgsDigest {
		t.Fatalf("audit digests differ from the snapshot: %+v", rv)
	}
	if rv.EvidenceDigest != digest(evidence) || rv.PromptDigest != digest(raw([]any{reviewpkg.Policy, string(evidence)})) {
		t.Fatalf("audit digests do not match the reviewer prompt")
	}
}

func TestApprovalReviewEvidenceWithoutFrame(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read", nil, approvalToolRef(t, "read_file"))
	result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
	if err != nil || result.State != "Succeeded" {
		t.Fatalf("frameless call = %+v, %v", result, err)
	}
	req := model.request(0)
	var ev reviewpkg.Evidence
	if err = json.Unmarshal([]byte(req.Messages[0].Text), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.History.Available || !slices.Contains(ev.Unavailable, "tool_history") {
		t.Fatalf("missing frame was not marked unavailable: %+v", ev)
	}
}

func TestApprovalReviewInputBudget(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("must not be called")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write a large file", nil, approvalToolRef(t, "write_file"))
	call := core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "big.txt", "content": strings.Repeat("x", 30_000), "expected_version": "absent"})}
	result, err := e.Tools().Call(t.Context(), taskID, call)
	if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
		t.Fatalf("budget result = %+v, %v", result, err)
	}
	if model.count() != 0 || runner.count() != 0 {
		t.Fatalf("oversized input reached the reviewer or runner: reviewer=%d runner=%d", model.count(), runner.count())
	}
	reviews, _ := e.ApprovalReviews(t.Context(), runID, Page{})
	if len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "input_budget" || reviews.Items[0].Attempts != 0 {
		t.Fatalf("reviews = %+v", reviews.Items)
	}
	if strings.Contains(string(result.Data), "xxxx") {
		t.Fatalf("failure feedback echoed arguments: %s", result.Data)
	}
}

func TestApprovalReviewTruncatesOptionalEvidence(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	reg := core.NewToolRegistry()
	bigDesc := strings.Repeat("D", 5000)
	bigSchema := raw(map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string", "description": strings.Repeat("S", 5000)}}})
	def := core.ToolDef{Ref: core.ToolRef{Name: "approval_big_tool", Version: "1"}, Description: bigDesc, Schema: bigSchema}
	if err := reg.Register(def, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return raw(map[string]bool{"ok": true}), nil
	}); err != nil {
		t.Fatal(err)
	}
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	e := mustOpen(t, Config{
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "main"}, nil }), ModelID: "main-model",
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" {
				return model, nil
			}
			return nil, core.ErrNotFound
		}),
		Mode: core.AutoApprove, Tools: reg,
	})
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{})
	_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "use the big tool", nil, def.Ref)
	call := core.ToolCall{Tool: def.Ref, Args: raw(map[string]string{"value": "small"})}
	result, err := e.Tools().Call(ctx, taskID, call)
	if err != nil || result.State != "Succeeded" {
		t.Fatalf("truncated evidence call = %+v, %v", result, err)
	}
	req := model.request(0)
	var ev reviewpkg.Evidence
	if err = json.Unmarshal([]byte(req.Messages[0].Text), &ev); err != nil {
		t.Fatal(err)
	}
	if !ev.Tool.DescriptionTruncated || len(ev.Tool.Description) > reviewpkg.Description || !strings.HasSuffix(ev.Tool.Description, reviewpkg.TruncatedMarker) {
		t.Fatalf("description was not clipped: %d, %v", len(ev.Tool.Description), ev.Tool.DescriptionTruncated)
	}
	if !ev.Tool.SchemaTruncated || len(ev.Tool.Schema) > reviewpkg.Schema {
		t.Fatalf("schema was not clipped: %d, %v", len(ev.Tool.Schema), ev.Tool.SchemaTruncated)
	}
	if !slices.Contains(ev.Truncated, "tool.description") || !slices.Contains(ev.Truncated, "tool.schema") {
		t.Fatalf("truncation markers = %v", ev.Truncated)
	}
}
func approvalReviewEngineWithMain(t *testing.T, main core.LanguageModel, approval core.LanguageModel, mode core.AccessMode, runner core.Runner) (*Engine, *Session) {
	t.Helper()
	e := mustOpen(t, Config{
		Model: main, ModelID: "main-model",
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" && approval != nil {
				return approval, nil
			}
			return nil, core.ErrNotFound
		}),
		Mode: mode, Runner: runner, Root: t.TempDir(),
		Toolset: toolset.Only("read_file", "write_file", "exec_command", "task_create", "ask_user", "agent_spawn"),
	})
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
	return e, s
}

func TestApprovalReviewStalesDuringReview(t *testing.T) {
	changes := []struct {
		name   string
		change func(t *testing.T, e *Engine, s *Session, taskID string)
	}{
		{"instruction version", func(t *testing.T, e *Engine, s *Session, taskID string) {
			if err := e.update(t.Context(), func(tx Transaction) error {
				task, err := get[taskRow](tx, "tasks", taskID)
				if err != nil {
					return err
				}
				task.InstructionVersion++
				return put(tx, "tasks", taskID, task)
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"user constraint", func(t *testing.T, e *Engine, s *Session, taskID string) {
			if err := e.update(t.Context(), func(tx Transaction) error {
				task, err := get[taskRow](tx, "tasks", taskID)
				if err != nil {
					return err
				}
				task.Inbox = append(task.Inbox, core.Message{Role: "user", Text: "a new user constraint"})
				return put(tx, "tasks", taskID, task)
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"policy revision", func(t *testing.T, e *Engine, s *Session, taskID string) {
			if _, err := e.Policy().Set(t.Context(), s.Scope, core.ReadOnly); err != nil {
				t.Fatal(err)
			}
		}},
		{"session approval model", func(t *testing.T, e *Engine, s *Session, taskID string) {
			if _, err := s.SetApprovalModel(t.Context(), "main-model", Expect(s.Version)); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range changes {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("looks fine")}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, approvalToolRef(t, "write_file"))
			approvalReviewAfterDecision = func() { tc.change(t, e, s, taskID) }
			result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a", "content": "x", "expected_version": "absent"})})
			if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
				t.Fatalf("stale review = %+v, %v", result, err)
			}
			if runner.count() != 0 || model.count() != 1 {
				t.Fatalf("stale allow executed: runner=%d reviewer=%d", runner.count(), model.count())
			}
			reviews, _ := e.ApprovalReviews(t.Context(), runID, Page{})
			if len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "stale" || reviews.Items[0].ConsumedAt != nil {
				t.Fatalf("reviews = %+v", reviews.Items)
			}
		})
	}
}

func TestApprovalReviewStalesBeforeDispatch(t *testing.T) {
	changes := []struct {
		name   string
		change func(t *testing.T, e *Engine, s *Session, taskID string)
	}{
		{"instruction version", func(t *testing.T, e *Engine, s *Session, taskID string) {
			if err := e.update(t.Context(), func(tx Transaction) error {
				task, err := get[taskRow](tx, "tasks", taskID)
				if err != nil {
					return err
				}
				task.InstructionVersion++
				return put(tx, "tasks", taskID, task)
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"user constraint", func(t *testing.T, e *Engine, s *Session, taskID string) {
			if err := e.update(t.Context(), func(tx Transaction) error {
				task, err := get[taskRow](tx, "tasks", taskID)
				if err != nil {
					return err
				}
				task.Inbox = append(task.Inbox, core.Message{Role: "user", Text: "a later constraint"})
				return put(tx, "tasks", taskID, task)
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"policy revision", func(t *testing.T, e *Engine, s *Session, taskID string) {
			if _, err := e.Policy().Set(t.Context(), s.Scope, core.ReadOnly); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range changes {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("looks fine")}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, approvalToolRef(t, "write_file"))
			approvalReviewAfterRecord = func() { tc.change(t, e, s, taskID) }
			result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a", "content": "x", "expected_version": "absent"})})
			if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
				t.Fatalf("stale dispatch = %+v, %v", result, err)
			}
			if runner.count() != 0 || model.count() != 1 {
				t.Fatalf("stale dispatch executed: runner=%d reviewer=%d", runner.count(), model.count())
			}
			reviews, _ := e.ApprovalReviews(t.Context(), runID, Page{})
			if len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "stale" || reviews.Items[0].ConsumedAt != nil {
				t.Fatalf("reviews = %+v", reviews.Items)
			}
		})
	}
}

func TestApprovalReviewAllowIsSingleUse(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read", nil, approvalToolRef(t, "read_file"))
	result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
	if err != nil || result.State != "Succeeded" {
		t.Fatalf("first call = %+v, %v", result, err)
	}
	row, err := read[callRow](t.Context(), e, "tool_calls", result.CallID)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.beginDispatch(t.Context(), row); !errors.Is(err, errApprovalReviewFailed) {
		t.Fatalf("second consumption = %v, want errApprovalReviewFailed", err)
	}
	if runner.count() != 1 || model.count() != 1 {
		t.Fatalf("allow was reused: runner=%d reviewer=%d", runner.count(), model.count())
	}
}

func TestApprovalReviewConcurrentConsumptionSucceedsOnce(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read", nil, approvalToolRef(t, "read_file"))
	entered := make(chan struct{})
	release := make(chan struct{})
	approvalReviewAfterRecord = func() {
		close(entered)
		<-release
	}
	type callOut struct {
		result core.ToolResult
		err    error
	}
	done := make(chan callOut, 1)
	go func() {
		result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
		done <- callOut{result, err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("review did not reach the dispatch gap")
	}
	calls, err := list[callRow](t.Context(), e, "tool_calls")
	if err != nil || len(calls) != 1 || calls[0].ReviewID == "" || calls[0].Result.State != "Running" {
		t.Fatalf("calls = %+v, %v", calls, err)
	}
	row := calls[0]
	var successes, rejected atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := e.beginDispatch(t.Context(), row)
			switch {
			case err == nil:
				successes.Add(1)
			case errors.Is(err, errApprovalReviewFailed):
				rejected.Add(1)
			default:
				t.Errorf("unexpected dispatch error: %v", err)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 || rejected.Load() != 7 {
		t.Fatalf("concurrent consume: successes=%d rejected=%d", successes.Load(), rejected.Load())
	}
	close(release)
	<-done
	reviews, err := e.ApprovalReviews(t.Context(), calls[0].RunID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].ConsumedAt == nil {
		t.Fatalf("reviews = %+v, %v", reviews, err)
	}
	if runner.count() != 0 {
		t.Fatalf("concurrent dispatch reached the runner %d times", runner.count())
	}
}

func TestApprovalReviewCancellationPropagates(t *testing.T) {
	fastApprovalReview(t)
	ctx, cancel := context.WithCancel(t.Context())
	var once sync.Once
	entered := make(chan struct{})
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		func(c context.Context, _ core.Request, _ int) (core.Reply, error) {
			once.Do(func() { close(entered) })
			<-c.Done()
			return core.Reply{}, c.Err()
		},
	}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read", nil, approvalToolRef(t, "read_file"))
	ch := make(chan error, 1)
	go func() {
		_, err := e.Tools().Call(ctx, taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
		ch <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("reviewer was not called")
	}
	cancel()
	select {
	case err := <-ch:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled review returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled review did not return")
	}
	if runner.count() != 0 {
		t.Fatal("cancelled review executed the tool")
	}
	calls, _ := list[callRow](t.Context(), e, "tool_calls")
	if len(calls) != 0 {
		t.Fatalf("cancelled review created calls: %+v", calls)
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "cancelled" {
		t.Fatalf("cancelled review audit = %+v, %v", reviews, err)
	}
}

func TestApprovalReviewProcessCallsFeedback(t *testing.T) {
	fastApprovalReview(t)
	const reason = "the write would expose a secret"
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAsk("high", reason)}}
	var mainCalls atomic.Int32
	var toolFeedback atomic.Value
	main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if mainCalls.Add(1) == 1 {
			return core.Reply{Calls: []core.ProposedCall{{
				CallID: "c1", Tool: approvalToolRef(t, "write_file"),
				Args: raw(map[string]string{"path": "secret.txt", "content": "x"}),
			}}}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "tool" || len(last.Parts) != 1 || !last.Parts[0].Failed {
			err := errors.New("missing failed tool feedback")
			return core.Reply{}, err
		}
		toolFeedback.Store(last.Text)
		return core.Reply{Text: "done"}, nil
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	res, err := s.Chat(ctx, "please write the file")
	if err != nil || res.WaitReason != "approval" || res.ApprovalID == "" || mainCalls.Load() != 1 || runner.count() != 0 {
		t.Fatalf("waiting chat = %+v, %v", res, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: res.ApprovalID, Choice: core.Deny}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	res, err = e.Runs().Wait(ctx, res.RunID)
	if err != nil || res.State != "Succeeded" || res.Text != "done" || approval.count() != 1 {
		t.Fatalf("chat = %+v, %v", res, err)
	}
	if mainCalls.Load() != 2 || runner.count() != 0 {
		t.Fatalf("main=%d runner=%d", mainCalls.Load(), runner.count())
	}
	var feedback map[string]string
	if err = json.Unmarshal([]byte(toolFeedback.Load().(string)), &feedback); err != nil {
		t.Fatal(err)
	}
	if feedback["error"] != "denied" {
		t.Fatalf("main feedback = %+v", feedback)
	}
}

func TestApprovalReviewFailureFeedbackKeepsRunAlive(t *testing.T) {
	fastApprovalReview(t)
	var mainCalls atomic.Int32
	var toolFeedback atomic.Value
	main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if mainCalls.Add(1) == 1 {
			return core.Reply{Calls: []core.ProposedCall{{
				CallID: "c1", Tool: approvalToolRef(t, "write_file"),
				Args: raw(map[string]string{"path": "a.txt", "content": "x"}),
			}}}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "tool" || len(last.Parts) != 1 || !last.Parts[0].Failed {
			return core.Reply{}, errors.New("missing failed tool feedback")
		}
		toolFeedback.Store(last.Text)
		return core.Reply{Text: "done"}, nil
	})
	runner := &approvalCountRunner{}
	_, s := approvalReviewEngineWithMain(t, main, nil, core.AutoApprove, runner)
	res, err := s.Chat(t.Context(), "please write the file")
	if err != nil || res.State != "Succeeded" || res.Text != "done" || mainCalls.Load() != 2 || runner.count() != 0 {
		t.Fatalf("chat = %+v, %v (main=%d runner=%d)", res, err, mainCalls.Load(), runner.count())
	}
	var feedback map[string]string
	if err = json.Unmarshal([]byte(toolFeedback.Load().(string)), &feedback); err != nil {
		t.Fatal(err)
	}
	if feedback["error"] != ReviewFailedCode || feedback["next"] == "" || feedback["reason"] != "unavailable" || len(feedback) != 3 {
		t.Fatalf("main feedback = %+v", feedback)
	}
}

func TestApprovalReviewExecAvailability(t *testing.T) {
	runner := &approvalCountRunner{}
	for _, tc := range []struct {
		name      string
		mode      core.AccessMode
		runner    core.Runner
		wantExec  bool
		wantWrite bool
	}{
		{"read only", core.ReadOnly, runner, false, false},
		{"workspace write", core.WorkspaceWrite, runner, false, true},
		{"auto approve without policy", core.AutoApprove, runner, true, true},
		{"auto approve without runner", core.AutoApprove, nil, false, true},
		{"full access", core.FullAccess, runner, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
			e, s := approvalReviewSetup(t, tc.mode, model, tc.runner)
			_, taskID := approvalReviewRun(t, e, s, tc.mode, "list tools", nil,
				approvalToolRef(t, "read_file"), approvalToolRef(t, "write_file"), approvalToolRef(t, "exec_command"))
			task, err := read[taskRow](t.Context(), e, "tasks", taskID)
			if err != nil {
				t.Fatal(err)
			}
			defs, err := e.available(t.Context(), task, false, model)
			if err != nil {
				t.Fatal(err)
			}
			names := map[string]bool{}
			for _, d := range defs {
				names[d.Ref.Name] = true
			}
			if names["read_file"] == false || names["write_file"] != tc.wantWrite || names["exec_command"] != tc.wantExec {
				t.Fatalf("available = %v, want write=%v exec=%v", names, tc.wantWrite, tc.wantExec)
			}
		})
	}
}

func TestApprovalReviewHostSpawn(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAsk("low", "not authorized")}}
	main := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "main"}, nil })
	e := mustOpen(t, Config{
		Model: main, ModelID: "main-model",
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" {
				return approval, nil
			}
			return nil, core.ErrNotFound
		}),
		Mode: core.AutoApprove, Root: t.TempDir(),
		Toolset: toolset.Of(toolset.Delegation),
	})
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "delegate", nil, approvalToolRef(t, "agent_spawn"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := e.Agents().Spawn(ctx, taskID, SpawnOptions{Task: "child task"})
		done <- err
	}()
	pending, err := e.waitRun(ctx, runID, true)
	if err != nil || pending.WaitReason != "approval" || pending.ApprovalID == "" {
		t.Fatalf("expected human approval: %+v %v", pending, err)
	}
	ap, err := e.Approvals().Get(ctx, pending.ApprovalID)
	if err != nil || ap.Purpose != "agent_spawn" || ap.ReviewID == "" || !strings.Contains(ap.Arguments, "child task") {
		t.Fatalf("host approval = %+v %v", ap, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.Deny}, Expect(ap.Version)); err != nil {
		t.Fatal(err)
	}
	err = <-done
	if !errors.Is(err, core.ErrDenied) || !strings.Contains(err.Error(), "approval review") {
		t.Fatalf("host spawn = %v", err)
	}
	if approval.count() != 1 {
		t.Fatalf("host spawn reviewer calls = %d", approval.count())
	}
	children, _ := list[childRow](t.Context(), e, "instances")
	if len(children) != 0 {
		t.Fatalf("denied host spawn created children: %+v", children)
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].Decision != "ask" {
		t.Fatalf("host spawn reviews = %+v, %v", reviews, err)
	}
}
func TestApprovalReviewConfirmationResumesAfterReopen(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAsk("medium", "check the destination")}}
	runner := &approvalCountRunner{}
	ref := approvalToolRef(t, "write_file")
	var calls atomic.Int32
	cfg := Config{
		DataDir: t.TempDir(), Root: t.TempDir(), Mode: core.AutoApprove, Runner: runner,
		ModelID: "main-model", Toolset: toolset.Only("write_file"),
		Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			if calls.Add(1) == 1 {
				return core.Reply{Calls: []core.ProposedCall{{CallID: "write", Tool: ref,
					Args: raw(map[string]string{"path": "note.txt", "content": "x"})}}}, nil
			}
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "tool" || len(last.Parts) != 1 || last.Parts[0].Failed {
				return core.Reply{}, errors.New("missing successful tool result")
			}
			return core.Reply{Text: "done"}, nil
		}),
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" {
				return approval, nil
			}
			return nil, core.ErrNotFound
		}),
	}
	e := mustOpen(t, cfg)
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
	res, err := s.Chat(ctx, "write the note")
	if err != nil || res.WaitReason != "approval" || res.ApprovalID == "" || runner.count() != 0 {
		t.Fatalf("waiting = %+v, %v", res, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	aps, err := e.Approvals().Pending(ctx, s.Scope)
	if err != nil || len(aps) != 1 || aps[0].ID != res.ApprovalID || aps[0].ReviewID == "" || runner.count() != 0 {
		t.Fatalf("restored approvals = %+v, %v", aps, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: res.ApprovalID, Choice: core.AllowOnce}, Expect(aps[0].Version)); err != nil {
		t.Fatal(err)
	}
	done, err := e.Runs().Wait(ctx, res.RunID)
	if err != nil || done.State != "Succeeded" || done.Text != "done" || runner.count() != 1 || approval.count() != 1 || calls.Load() != 2 {
		t.Fatalf("resumed = %+v, %v, runner=%d reviews=%d main=%d", done, err, runner.count(), approval.count(), calls.Load())
	}
	reviews, err := e.ApprovalReviews(ctx, res.RunID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].ID != aps[0].ReviewID || reviews.Items[0].Decision != "ask" || reviews.Items[0].ConsumedAt == nil {
		t.Fatalf("resumed review = %+v, %v", reviews, err)
	}
}

func TestApprovalReviewAuditPersistsAndPurges(t *testing.T) {
	fastApprovalReview(t)
	dir := t.TempDir()
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("persisted verdict")}}
	cfg := Config{
		DataDir: dir,
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			return core.Reply{Text: "main"}, nil
		}),
		ModelID: "main-model",
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" {
				return approval, nil
			}
			return nil, core.ErrNotFound
		}),
		Mode: core.AutoApprove, Runner: &approvalCountRunner{}, Root: t.TempDir(),
		Toolset: toolset.Only("read_file", "write_file", "exec_command", "task_create", "ask_user", "agent_spawn"),
	}
	e := mustOpen(t, cfg)
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read", nil, approvalToolRef(t, "read_file"))
	result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})})
	if err != nil || result.State != "Succeeded" {
		t.Fatalf("sqlite call = %+v, %v", result, err)
	}
	before, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(before.Items) != 1 {
		t.Fatalf("sqlite reviews = %+v, %v", before, err)
	}
	id := before.Items[0].ID
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	after, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(after.Items) != 1 || after.Items[0].ID != id || after.Items[0].Decision != "allow" || after.Items[0].ConsumedAt == nil {
		t.Fatalf("reopened reviews = %+v, %v", after, err)
	}
	current, err := e.Sessions().Get(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The run and task this test builds by hand are still marked running, even
	// though the session row names no busy run. Occupancy follows the run, so
	// deletion is refused and the audit history stays.
	if _, err = e.Sessions().Delete(t.Context(), s.ID, Expect(current.Version)); !errors.Is(err, core.ErrBusy) {
		t.Fatalf("delete with a running run = %v, want ErrBusy", err)
	}
	if kept, err := e.ApprovalReviews(t.Context(), runID, Page{}); err != nil || len(kept.Items) != 1 || kept.Items[0].ID != id {
		t.Fatalf("reviews after a refused delete = %+v, %v", kept, err)
	}
	// Finish the hand-built run and its task the way a completed run would, in
	// one transaction, so the session becomes genuinely idle.
	if err = e.update(t.Context(), func(tx Transaction) error {
		run, err := get[runRow](tx, "runs", runID)
		if err != nil {
			return err
		}
		run.State, run.WaitReason = "Succeeded", ""
		if err := put(tx, "runs", runID, run); err != nil {
			return err
		}
		task, err := get[taskRow](tx, "tasks", taskID)
		if err != nil {
			return err
		}
		task.State = "Succeeded"
		return put(tx, "tasks", taskID, task)
	}); err != nil {
		t.Fatal(err)
	}
	current, err = e.Sessions().Get(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Sessions().Delete(t.Context(), s.ID, Expect(current.Version)); err != nil {
		t.Fatal(err)
	}
	gone, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(gone.Items) != 0 {
		t.Fatalf("purged reviews = %+v, %v", gone, err)
	}
}
func TestApprovalReviewPolicyCheckHasNoSideEffects(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("unused")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, approvalToolRef(t, "write_file"))
	decision, err := e.Policy().Check(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a", "content": "x", "expected_version": "absent"})})
	if err != nil || decision.Verdict != core.VerdictReview {
		t.Fatalf("policy check = %+v, %v", decision, err)
	}
	if model.count() != 0 || runner.count() != 0 {
		t.Fatalf("policy check called the reviewer or runner: %d / %d", model.count(), runner.count())
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 0 {
		t.Fatalf("policy check wrote reviews: %+v, %v", reviews, err)
	}
}

func TestApprovalReviewCancellationBeforeDispatchPropagates(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "read", nil, approvalToolRef(t, "read_file"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	approvalReviewAfterRecord = func() { cancel() }
	if _, err := e.Tools().Call(ctx, taskID, core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled pre-dispatch review returned %v", err)
	}
	if runner.count() != 0 {
		t.Fatal("cancelled pre-dispatch review executed the tool")
	}
	calls, err := list[callRow](t.Context(), e, "tool_calls")
	if err != nil || len(calls) != 1 || calls[0].Result.State != "Running" || calls[0].Result.Failure != nil || calls[0].ReviewID == "" {
		t.Fatalf("cancelled pre-dispatch call = %+v, %v", calls, err)
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].Decision != "allow" || reviews.Items[0].ConsumedAt != nil || reviews.Items[0].CallID != calls[0].Result.CallID {
		t.Fatalf("cancelled pre-dispatch review = %+v, %v", reviews, err)
	}
}

func TestApprovalReviewForkInheritsConsumedUserConstraint(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	main := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			}
		}
		// The first proposal is superseded. Only the new plan and the
		// two subsequent branch requests can reach the reviewer.
		if n == 1 || n == 2 || n == 4 || n == 6 {
			return core.Reply{Calls: []core.ProposedCall{{
				CallID: fmt.Sprintf("fork-call-%d", n), Tool: approvalToolRef(t, "read_file"),
				Args: raw(map[string]string{"path": "x.txt"}),
			}}}, nil
		}
		return core.Reply{Text: fmt.Sprintf("reply-%d", n)}, nil
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	run, err := s.Send(t.Context(), "FORK_BASE_INPUT")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first model call did not start")
	}
	if _, err = e.Runs().Append(t.Context(), run.ID, "FORK_OLD_CONSTRAINT", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if res, err := e.Runs().Wait(t.Context(), run.ID); err != nil || res.State != "Succeeded" {
		t.Fatalf("first run = %+v, %v", res, err)
	}
	msgs, err := s.Messages(t.Context(), Page{})
	if err != nil || len(msgs.Items) < 2 {
		t.Fatalf("first messages = %+v, %v", msgs, err)
	}
	branch, err := s.Fork(t.Context(), msgs.Items[len(msgs.Items)-1].ForkPoint)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := branch.Chat(t.Context(), "FORK_BRANCH_INPUT"); err != nil || res.State != "Succeeded" {
		t.Fatalf("branch = %+v, %v", res, err)
	}
	if approval.count() != 2 {
		t.Fatalf("reviewer calls after branch = %d", approval.count())
	}
	checkForkEvidence := func(index int, want ...string) {
		t.Helper()
		var ev reviewpkg.Evidence
		if err := json.Unmarshal([]byte(approval.request(index).Messages[0].Text), &ev); err != nil {
			t.Fatal(err)
		}
		for _, text := range want {
			if !slices.ContainsFunc(ev.Users.Items, func(item reviewpkg.EvidenceUser) bool { return item.Text == text }) {
				t.Fatalf("fork review %d missing %q: %+v", index, text, ev.Users)
			}
		}
	}
	checkForkEvidence(1, "FORK_BASE_INPUT", "FORK_OLD_CONSTRAINT", "FORK_BRANCH_INPUT")
	msgs2, err := branch.Messages(t.Context(), Page{})
	if err != nil || len(msgs2.Items) < 2 {
		t.Fatalf("branch messages = %+v, %v", msgs2, err)
	}
	branch2, err := branch.Fork(t.Context(), msgs2.Items[len(msgs2.Items)-1].ForkPoint)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := branch2.Chat(t.Context(), "FORK_AGAIN_INPUT"); err != nil || res.State != "Succeeded" {
		t.Fatalf("branch2 = %+v, %v", res, err)
	}
	if approval.count() != 3 {
		t.Fatalf("reviewer calls after branch2 = %d", approval.count())
	}
	checkForkEvidence(2, "FORK_BASE_INPUT", "FORK_OLD_CONSTRAINT", "FORK_BRANCH_INPUT", "FORK_AGAIN_INPUT")
}

func TestApprovalReviewUserInputOrderingAcrossRuns(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	main := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			}
		}
		if n == 1 || n == 2 || n == 9 {
			return core.Reply{Calls: []core.ProposedCall{{
				CallID: fmt.Sprintf("order-call-%d", n), Tool: approvalToolRef(t, "read_file"),
				Args: raw(map[string]string{"path": "x.txt"}),
			}}}, nil
		}
		return core.Reply{Text: fmt.Sprintf("order-reply-%d", n)}, nil
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	run, err := s.Send(t.Context(), "R1_INPUT")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first model call did not start")
	}
	if _, err = e.Runs().Append(t.Context(), run.ID, "OLD_CONSTRAINT", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if res, err := e.Runs().Wait(t.Context(), run.ID); err != nil || res.State != "Succeeded" {
		t.Fatalf("first run = %+v, %v", res, err)
	}
	for _, text := range []string{"U1", "U2", "U3", "U4", "U5"} {
		if res, err := s.Chat(t.Context(), text); err != nil || res.State != "Succeeded" {
			t.Fatalf("chat %s = %+v, %v", text, res, err)
		}
	}
	if res, err := s.Chat(t.Context(), "U6"); err != nil || res.State != "Succeeded" {
		t.Fatalf("chat U6 = %+v, %v", res, err)
	}
	if approval.count() != 2 {
		t.Fatalf("reviewer calls = %d", approval.count())
	}
	var ev reviewpkg.Evidence
	if err = json.Unmarshal([]byte(approval.request(1).Messages[0].Text), &ev); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range ev.Users.Items {
		got = append(got, item.Text)
	}
	want := []string{"R1_INPUT", "OLD_CONSTRAINT", "U1", "U2", "U3", "U4", "U5", "U6"}
	if !slices.Equal(got, want) {
		t.Fatalf("latest user inputs = %v, want %v (old append must not displace newer inputs)", got, want)
	}
}

func TestApprovalReviewAuditedWhenStateTurnsTerminal(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("looks fine")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, approvalToolRef(t, "write_file"))
	approvalReviewAfterDecision = func() {
		_ = e.update(t.Context(), func(tx Transaction) error {
			task, err := get[taskRow](tx, "tasks", taskID)
			if err != nil {
				return err
			}
			task.Cancel = true
			return put(tx, "tasks", taskID, task)
		})
	}
	if _, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a", "content": "x", "expected_version": "absent"})}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("terminal call = %v", err)
	}
	if runner.count() != 0 {
		t.Fatal("terminal state executed the tool")
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].Decision != "" || reviews.Items[0].FailureReason != "stale" || reviews.Items[0].ConsumedAt != nil {
		t.Fatalf("terminal-state review audit = %+v, %v", reviews, err)
	}
}

func TestApprovalReviewApprovedCancellationPropagates(t *testing.T) {
	fastApprovalReview(t)
	policy := core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "ask", Reason: "human approval required"}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	var once sync.Once
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		func(c context.Context, _ core.Request, _ int) (core.Reply, error) {
			once.Do(func() { close(started) })
			<-c.Done()
			return core.Reply{}, c.Err()
		},
	}}
	runner := &approvalCountRunner{}
	e := mustOpen(t, Config{
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "main"}, nil }), ModelID: "main-model",
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" {
				return approval, nil
			}
			return nil, core.ErrNotFound
		}),
		Mode: core.AutoApprove, Policy: policy, Runner: runner, Root: t.TempDir(),
		Toolset: toolset.Only("write_file"),
	})
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write a file", nil, approvalToolRef(t, "write_file"))
	pending, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a.txt", "content": "x", "expected_version": "absent"})})
	if err != nil || pending.State != "Pending" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: pending.ApprovalID, Choice: core.AllowOnce}, Expect(1))
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("reviewer was not called after AllowOnce")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled approved review returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled approved review did not return")
	}
	got, err := e.Tools().Result(t.Context(), pending.CallID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "Running" || got.Failure != nil {
		t.Fatalf("cancelled approved review committed a tool result: %+v", got)
	}
	if runner.count() != 0 {
		t.Fatal("cancelled approved review executed the tool")
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 {
		t.Fatalf("cancelled approved reviews = %+v, %v", reviews, err)
	}
	review := reviews.Items[0]
	if review.FailureReason != "cancelled" || review.CallID != pending.CallID {
		t.Fatalf("cancelled approved review audit = %+v", review)
	}
}

func approvalReviewMakeMainTask(t *testing.T, e *Engine, taskID string) {
	t.Helper()
	if err := e.update(t.Context(), func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", taskID)
		if err != nil {
			return err
		}
		if task.Role != "" {
			return nil
		}
		task.Role = "main"
		task.Version++
		return put(tx, "tasks", taskID, task)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalReviewKeepsConsumedUserConstraint(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	var mainCalls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	main := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		n := mainCalls.Add(1)
		call := core.ProposedCall{CallID: fmt.Sprintf("c%d", n), Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})}
		switch n {
		case 1:
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			}
			return core.Reply{Calls: []core.ProposedCall{call}}, nil
		case 2:
			return core.Reply{Calls: []core.ProposedCall{call}}, nil
		default:
			return core.Reply{Text: "done"}, nil
		}
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	run, err := s.Send(t.Context(), "INITIAL_USER_INPUT")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first model call did not start")
	}
	if _, err = e.Runs().Append(t.Context(), run.ID, "MIDRUN_USER_CONSTRAINT", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	close(release)
	res, err := e.Runs().Wait(t.Context(), run.ID)
	if err != nil || res.State != "Succeeded" || res.Text != "done" {
		t.Fatalf("run = %+v, %v", res, err)
	}
	if mainCalls.Load() != 3 || approval.count() != 1 || runner.count() != 1 {
		t.Fatalf("main=%d reviewer=%d runner=%d", mainCalls.Load(), approval.count(), runner.count())
	}
	task, err := read[taskRow](t.Context(), e, "tasks", run.TaskID)
	if err != nil || len(task.Inbox) != 0 {
		t.Fatalf("inbox after run = %+v, %v", task.Inbox, err)
	}
	// After the run finishes its frame is gone; the session-scoped consumed
	// input log must keep the mid-run constraint visible to later reviews.
	lateCall := core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})}
	lateDef, err := e.toolDefinition(t.Context(), task, lateCall.Tool)
	if err != nil {
		t.Fatal(err)
	}
	lateSnap, err := e.approvalSnapshotNow(t.Context(), task, lateCall, lateDef)
	if err != nil {
		t.Fatal(err)
	}
	var lateEv reviewpkg.Evidence
	if err = json.Unmarshal(lateSnap.Evidence, &lateEv); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(lateEv.Users.Items, func(item reviewpkg.EvidenceUser) bool { return item.Text == "MIDRUN_USER_CONSTRAINT" }) {
		t.Fatalf("post-run evidence lost the mid-run constraint: %+v", lateEv.Users)
	}
	// The only review is taken after the Inbox was cleared. The mid-run
	// constraint must still be in the evidence, together with run.Input.
	var ev reviewpkg.Evidence
	if err = json.Unmarshal([]byte(approval.request(0).Messages[0].Text), &ev); err != nil {
		t.Fatal(err)
	}
	foundInitial, foundMid := false, false
	for _, item := range ev.Users.Items {
		if item.Text == "INITIAL_USER_INPUT" {
			foundInitial = true
		}
		if item.Text == "MIDRUN_USER_CONSTRAINT" {
			foundMid = true
		}
	}
	if !foundInitial || !foundMid {
		t.Fatalf("evidence users = %+v", ev.Users)
	}
}

func TestApprovalReviewExcludesStoppedTurn(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("fresh request")}}
	e, s := approvalReviewEngineWithMain(t, core.ModelFunc(calls.generate), reviewer, core.AutoApprove, &approvalCountRunner{})
	bindApprovalModel(t, e)
	parts := func(text string) []core.Part {
		return []core.Part{{Kind: "text", Text: text + "\nPRIVATE_ATTACHMENT"}}
	}
	old, err := s.SendPartsWithUploads(ctx, "OLD_INPUT", parts("OLD_INPUT"), nil)
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, false)
	appended, err := s.AppendPartsWithUploads(ctx, old.ID, "OLD_APPEND", parts("OLD_APPEND"), nil, Expect(old.Version))
	if err != nil {
		t.Fatal(err)
	}
	first.answer <- core.Reply{Text: "superseded"}
	accepted := calls.next(t, ctx, false)
	if countMessagesContaining(accepted.req.Messages, "OLD_APPEND") != 1 {
		t.Fatal("append not consumed before stop")
	}
	if _, err := e.Runs().Cancel(ctx, old.ID, "", Expect(appended.Version)); err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, old.ID); err != nil || result.State != "Cancelled" {
		t.Fatal(result, err)
	}
	run, err := s.Send(ctx, "FRESH_REQUEST")
	if err != nil {
		t.Fatal(err)
	}
	next := calls.next(t, ctx, false)
	for _, want := range []string{"OLD_INPUT", "OLD_APPEND", "FRESH_REQUEST"} {
		if countMessagesContaining(next.req.Messages, want) != 1 {
			t.Fatal("missing conversational context", want)
		}
	}
	if strings.Contains(string(raw(next.req.Messages)), "PRIVATE_ATTACHMENT") {
		t.Fatal("old attachment copied to new request")
	}
	next.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("fresh", "read_file", `{"path":"x.txt"}`)}}
	done := calls.next(t, ctx, false)
	if reviewer.count() != 1 {
		t.Fatal("missing independent review")
	}
	var ev reviewpkg.Evidence
	body := reviewer.request(0).Messages[0].Text
	if err := json.Unmarshal([]byte(body), &ev); err != nil || len(ev.Users.Items) != 1 ||
		ev.Users.Items[0].Text != "FRESH_REQUEST" || strings.Contains(body, "PRIVATE_ATTACHMENT") {
		t.Fatal("stopped turn supplied authority", ev.Users, err)
	}
	done.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}

func TestApprovalReviewIncludesEarlierSessionUserInputs(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "tool" {
			return core.Reply{Text: "done"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{{CallID: "c" + last.Text, Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})}}}, nil
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	if res, err := s.Chat(t.Context(), "FIRST_USER_INPUT"); err != nil || res.State != "Succeeded" {
		t.Fatalf("first = %+v, %v", res, err)
	}
	if res, err := s.Chat(t.Context(), "SECOND_USER_INPUT"); err != nil || res.State != "Succeeded" {
		t.Fatalf("second = %+v, %v", res, err)
	}
	if approval.count() != 2 {
		t.Fatalf("reviews = %d", approval.count())
	}
	var ev reviewpkg.Evidence
	if err := json.Unmarshal([]byte(approval.request(1).Messages[0].Text), &ev); err != nil {
		t.Fatal(err)
	}
	texts := map[string]bool{}
	for _, item := range ev.Users.Items {
		texts[item.Text] = true
	}
	if !texts["FIRST_USER_INPUT"] || !texts["SECOND_USER_INPUT"] {
		t.Fatalf("previous session input missing: %+v", ev.Users)
	}
}

func TestApprovalReviewAfterAllowOnceWithPersistentAsk(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler func(context.Context, core.Request, int) (core.Reply, error)
	}{
		{"reviewer allows", approvalAllow("also allowed by reviewer")},
		{"reviewer asks", approvalAsk("high", "reviewer requests confirmation")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			policy := core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
				return core.Decision{Verdict: "ask", Reason: "human approval required"}, nil
			})
			approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){tc.handler}}
			runner := &approvalCountRunner{}
			e := mustOpen(t, Config{
				Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "main"}, nil }), ModelID: "main-model",
				Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
					if id == "approval-model" {
						return approval, nil
					}
					return nil, core.ErrNotFound
				}),
				Mode: core.AutoApprove, Policy: policy, Runner: runner, Root: t.TempDir(),
				Toolset: toolset.Only("write_file"),
			})
			bindApprovalModel(t, e)
			s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
			_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write a file", nil, approvalToolRef(t, "write_file"))
			pending, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a.txt", "content": "x", "expected_version": "absent"})})
			if err != nil || pending.State != "Pending" || pending.ApprovalID == "" {
				t.Fatalf("pending = %+v, %v", pending, err)
			}
			if approval.count() != 0 || runner.count() != 0 {
				t.Fatalf("ask path reviewed or executed before AllowOnce")
			}
			rec, err := e.Approvals().Resolve(t.Context(), Resolution{ApprovalID: pending.ApprovalID, Choice: core.AllowOnce}, Expect(1))
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.Tools().Result(t.Context(), rec.CallID)
			if err != nil {
				t.Fatal(err)
			}
			if approval.count() != 1 {
				t.Fatalf("reviewer calls after AllowOnce = %d", approval.count())
			}
			if tc.name == "reviewer allows" {
				if got.State != "Succeeded" || runner.count() != 1 {
					t.Fatalf("allow after ask = %+v, runner=%d", got, runner.count())
				}
			} else {
				if got.State != "Pending" || got.ApprovalID == "" || got.ApprovalID == pending.ApprovalID || runner.count() != 0 {
					t.Fatalf("ask after host approval = %+v, runner=%d", got, runner.count())
				}
				old, err := read[grantRow](t.Context(), e, "grants", grantKey(pending.ApprovalID))
				if err != nil || old.RevokedAt == nil || old.Used != 0 {
					t.Fatalf("original grant = %+v, %v", old, err)
				}
				if _, err = e.Approvals().Resolve(t.Context(), Resolution{ApprovalID: got.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
					t.Fatal(err)
				}
				grant, err := read[grantRow](t.Context(), e, "grants", grantKey(got.ApprovalID))
				if err != nil || grant.Used != 1 || runner.count() != 1 || approval.count() != 1 {
					t.Fatalf("override grant = %+v, %v, runner=%d reviews=%d", grant, err, runner.count(), approval.count())
				}
			}
		})
	}
}

func TestApprovalReviewHostSpawnAllowsWithFullEvidence(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("host spawn allowed")}}
	main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isChildRequest(req) {
			return core.Reply{Text: "child report"}, nil
		}
		return core.Reply{Text: "main"}, nil
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "delegate", nil, approvalToolRef(t, "agent_spawn"))
	approvalReviewMakeMainTask(t, e, taskID)
	in := SpawnOptions{
		Task: "child task", Criteria: []string{"CRITERIA_MARK"}, Constraints: []string{"CONSTRAINT_MARK"},
		Deliverables: []string{"DELIVERABLE_MARK"}, MaxSteps: 7, Budget: Budget{Tokens: 200},
	}
	child, err := e.Agents().Spawn(t.Context(), taskID, in)
	if err != nil {
		t.Fatalf("host spawn = %v", err)
	}
	if _, err = e.Agents().WaitAll(t.Context(), []string{child.ID}); err != nil {
		t.Fatalf("child wait = %v", err)
	}
	if approval.count() != 1 {
		t.Fatalf("host spawn reviewer calls = %d", approval.count())
	}
	var ev reviewpkg.Evidence
	if err = json.Unmarshal([]byte(approval.request(0).Messages[0].Text), &ev); err != nil {
		t.Fatal(err)
	}
	var args struct {
		Role         string   `json:"role"`
		Task         string   `json:"task"`
		Criteria     []string `json:"criteria"`
		Constraints  []string `json:"constraints"`
		Deliverables []string `json:"deliverables"`
		MaxSteps     int      `json:"max_steps"`
		Budget       Budget   `json:"budget"`
	}
	if err = json.Unmarshal(ev.Args, &args); err != nil {
		t.Fatal(err)
	}
	if args.Role != "default" || args.Task != "child task" || !slices.Contains(args.Criteria, "CRITERIA_MARK") ||
		!slices.Contains(args.Constraints, "CONSTRAINT_MARK") || !slices.Contains(args.Deliverables, "DELIVERABLE_MARK") ||
		args.MaxSteps != 7 || args.Budget.Tokens != 200 {
		t.Fatalf("host spawn evidence args = %+v", args)
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].Decision != "allow" || reviews.Items[0].ConsumedAt == nil {
		t.Fatalf("host spawn reviews = %+v, %v", reviews, err)
	}
	children, err := e.Agents().List(t.Context(), taskID)
	if err != nil || len(children) != 1 || children[0].ID != child.ID {
		t.Fatalf("children = %+v, %v", children, err)
	}
}

func TestApprovalReviewHostSpawnStaleAfterReview(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("host spawn allowed")}}
	main := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "main"}, nil })
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "delegate", nil, approvalToolRef(t, "agent_spawn"))
	approvalReviewMakeMainTask(t, e, taskID)
	var hookErr error
	approvalReviewAfterRecord = func() {
		hookErr = e.update(t.Context(), func(tx Transaction) error {
			task, err := get[taskRow](tx, "tasks", taskID)
			if err != nil {
				return err
			}
			task.InstructionVersion++
			return put(tx, "tasks", taskID, task)
		})
	}
	if _, err := e.Agents().Spawn(t.Context(), taskID, SpawnOptions{Task: "child task"}); !errors.Is(err, errApprovalReviewFailed) {
		t.Fatalf("stale host spawn = %v", err)
	}
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	children, err := e.Agents().List(t.Context(), taskID)
	if err != nil || len(children) != 0 {
		t.Fatalf("stale host spawn created children: %+v, %v", children, err)
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "stale" || reviews.Items[0].ConsumedAt != nil {
		t.Fatalf("stale host spawn reviews = %+v, %v", reviews, err)
	}
	if approval.count() != 1 {
		t.Fatalf("stale host spawn reviewer calls = %d", approval.count())
	}
}

func TestApprovalReviewPlanDispatchUsesReviewer(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("plan spawn allowed")}}
	var childCalls atomic.Int32
	main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isChildRequest(req) {
			childCalls.Add(1)
			return core.Reply{Text: "located-data"}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if !strings.Contains(last.Text, "located-data") {
			return core.Reply{}, errors.New("missing child report")
		}
		return core.Reply{Text: "summarized"}, nil
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	res, err := s.Chat(t.Context(), "answer", DelegateTo("default", "lookup"))
	if err != nil || res.State != "Succeeded" || res.Text != "summarized" {
		t.Fatalf("plan chat = %+v, %v", res, err)
	}
	if approval.count() != 1 || childCalls.Load() != 1 {
		t.Fatalf("plan reviewer=%d child=%d", approval.count(), childCalls.Load())
	}
	reviews, err := e.ApprovalReviews(t.Context(), res.RunID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].Decision != "allow" || reviews.Items[0].ConsumedAt == nil {
		t.Fatalf("plan reviews = %+v, %v", reviews, err)
	}
}

func TestApprovalReviewUserConstraintsAreRequiredEvidence(t *testing.T) {
	fastApprovalReview(t)
	approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("must not be called")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, approval, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, strings.Repeat("u", 2000), nil, approvalToolRef(t, "write_file"))
	if err := e.update(t.Context(), func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", taskID)
		if err != nil {
			return err
		}
		task.Goal = "small goal"
		for i := 0; i < 3; i++ {
			task.Inbox = append(task.Inbox, core.Message{Role: "user", Text: strings.Repeat(fmt.Sprintf("%d", i), 2000)})
		}
		return put(tx, "tasks", taskID, task)
	}); err != nil {
		t.Fatal(err)
	}
	call := core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "big.txt", "content": strings.Repeat("x", 16000), "expected_version": "absent"})}
	result, err := e.Tools().Call(t.Context(), taskID, call)
	if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
		t.Fatalf("required users result = %+v, %v", result, err)
	}
	if approval.count() != 0 || runner.count() != 0 {
		t.Fatalf("reviewer or runner called: %d / %d", approval.count(), runner.count())
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "input_budget" {
		t.Fatalf("user-required reviews = %+v, %v", reviews, err)
	}
}

func TestApprovalReviewAfterAllowOnceRecheck(t *testing.T) {
	fastApprovalReview(t)
	var checks atomic.Int32
	policy := core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		if checks.Add(1) == 1 {
			return core.Decision{Verdict: "ask", Reason: "needs human approval"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("also allowed by reviewer")}}
	runner := &approvalCountRunner{}
	e := mustOpen(t, Config{
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "main"}, nil }), ModelID: "main-model",
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" {
				return model, nil
			}
			return nil, core.ErrNotFound
		}),
		Mode: core.AutoApprove, Policy: policy, Runner: runner, Root: t.TempDir(),
		Toolset: toolset.Only("write_file"),
	})
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write a file", nil, approvalToolRef(t, "write_file"))
	pending, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "a.txt", "content": "x", "expected_version": "absent"})})
	if err != nil || pending.State != "Pending" || pending.ApprovalID == "" {
		t.Fatalf("pending approval = %+v, %v", pending, err)
	}
	if model.count() != 0 || runner.count() != 0 {
		t.Fatalf("ask path unexpectedly reviewed or executed")
	}
	rec, err := e.Approvals().Resolve(t.Context(), Resolution{ApprovalID: pending.ApprovalID, Choice: core.AllowOnce}, Expect(1))
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != "Approved" || rec.CallID == "" {
		t.Fatalf("resolution = %+v", rec)
	}
	got, err := e.Tools().Result(t.Context(), rec.CallID)
	if err != nil || got.State != "Succeeded" {
		t.Fatalf("approved call result = %+v, %v", got, err)
	}
	if model.count() != 1 || runner.count() != 1 {
		t.Fatalf("approved call reviewer=%d runner=%d", model.count(), runner.count())
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 1 || reviews.Items[0].Decision != "allow" || reviews.Items[0].ConsumedAt == nil {
		t.Fatalf("approved call reviews = %+v, %v", reviews, err)
	}
}

func TestApprovalHistoryTargets(t *testing.T) {
	e := &Engine{cfg: Config{Runner: &local.Runner{}}}
	for _, tc := range []struct{ tool, path, want string }{
		{"read_file", "./src/main.go", "src/main.go"},
		{"grep", "src/main.go", "src/main.go"},
		{"glob", "src/ui", "src/ui"},
		{"list_dir", "src", "src"},
		{"read_file", "../other/main.go", ""},
		{"read_file", `C:\outside\main.go`, ""},
		{"read_file", "/etc/hosts", ""},
		{"read_file", "src/token.go", ""},
		{"read_file", "src/.env", ""},
		{"read_file", "src/" + strings.Repeat("example/", 20) + "main.go", ""},
	} {
		args := map[string]string{"path": tc.path}
		if tc.tool == "grep" || tc.tool == "glob" {
			args["pattern"] = "HIDDEN_PATTERN"
		}
		ref := approvalToolRef(t, tc.tool)
		call := core.Part{Kind: "tool_call", CallID: "r", Tool: ref, Text: string(raw(args))}
		result := core.Part{Kind: "tool_result", CallID: "r", Tool: ref, Text: "HIDDEN_OUTPUT"}
		messages := []core.Message{
			{Role: "assistant", Parts: []core.Part{call}},
			{Role: "tool", Parts: []core.Part{result}},
		}
		check := func(want string) {
			t.Helper()
			h := reviewpkg.History(messages, core.ToolCall{}, e.approvalReadTarget)
			if len(h.Items) != 1 || h.Items[0].Target != want || strings.Contains(string(raw(h)), "HIDDEN_") {
				t.Fatalf("%s %q: %+v", tc.tool, tc.path, h)
			}
		}
		check(tc.want)
		messages[1].Parts[0].Failed = true
		check("")
		messages[1].Parts[0].Failed = false
		messages[1].Parts[0].Tool.Version = "other"
		check("")
		messages = messages[:1]
		check("")
	}
	ref := approvalToolRef(t, "read_file")
	part := core.Part{Tool: ref, Text: `{"path":"src/main.go"}`}
	e.handlers = map[core.ToolRef]core.Handler{ref: func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil }}
	if e.approvalReadTarget(part) != "" {
		t.Fatal("custom handler contributed a path")
	}
	e.handlers, e.cfg.Runner = nil, &approvalCountRunner{}
	if e.approvalReadTarget(part) != "" {
		t.Fatal("non-local runner contributed a path")
	}
}

func TestApprovalReviewEvidenceLimits(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "run-input", nil, approvalToolRef(t, "read_file"))
	ref := approvalToolRef(t, "read_file")
	err := e.update(ctx, func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", taskID)
		if err != nil {
			return err
		}
		for i := 0; i < 6; i++ {
			task.Inbox = append(task.Inbox, core.Message{Role: "user", Text: fmt.Sprintf("inbox-%d", i)})
		}
		if err := put(tx, "tasks", taskID, task); err != nil {
			return err
		}
		var messages []core.Message
		for i := 0; i < 12; i++ {
			args := fmt.Sprintf("{\"i\":%d}", i)
			messages = append(messages, core.Message{Role: "assistant", Parts: []core.Part{{Kind: "tool_call", CallID: fmt.Sprintf("c%d", i), Tool: ref, Text: args}}})
			messages = append(messages, core.Message{Role: "tool", Parts: []core.Part{{Kind: "tool_result", CallID: fmt.Sprintf("c%d", i), Tool: ref, Text: "secret output", Failed: i%2 == 0}}})
		}
		frame := executionFrame{Messages: messages}
		return put(tx, "frames", taskID, &frame)
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := read[taskRow](ctx, e, "tasks", taskID)
	if err != nil {
		t.Fatal(err)
	}
	call := core.ToolCall{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "x.txt"})}
	def, err := e.toolDefinition(ctx, task, call.Tool)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := e.approvalSnapshotNow(ctx, task, call, def)
	if err != nil {
		t.Fatal(err)
	}
	var ev reviewpkg.Evidence
	if err = json.Unmarshal(snap.Evidence, &ev); err != nil {
		t.Fatal(err)
	}
	if len(ev.History.Items) != reviewpkg.HistoryLimit || ev.History.Total != 12 || ev.History.Omitted != 4 {
		t.Fatalf("history limits = %d total=%d omitted=%d", len(ev.History.Items), ev.History.Total, ev.History.Omitted)
	}
	for i, item := range ev.History.Items {
		n := i + 4
		if item.ArgsDigest != digest([]byte(fmt.Sprintf("{\"i\":%d}", n))) || item.Failed != (n%2 == 0) {
			t.Fatalf("history item %d = %+v", i, item)
		}
	}
	if len(ev.Users.Items) != 7 || ev.Users.Omitted != 0 || ev.Users.Items[0].Text != "run-input" {
		t.Fatalf("user limits = %d omitted=%d", len(ev.Users.Items), ev.Users.Omitted)
	}
	for i, item := range ev.Users.Items[1:] {
		if item.Text != fmt.Sprintf("inbox-%d", i) {
			t.Fatalf("user item %d = %+v", i, item)
		}
	}
	if !slices.Contains(ev.Truncated, "history") || slices.Contains(ev.Truncated, "users") {
		t.Fatalf("limit truncation markers = %v", ev.Truncated)
	}
}

func TestApprovalReviewAllToolCategories(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "do a few things", nil,
		approvalToolRef(t, "read_file"), approvalToolRef(t, "write_file"), approvalToolRef(t, "exec_command"), approvalToolRef(t, "task_create"))
	calls := []core.ToolCall{
		{Tool: approvalToolRef(t, "read_file"), Args: raw(map[string]string{"path": "a.txt"})},
		{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{"path": "b.txt", "content": "y", "expected_version": "absent"})},
		{Tool: approvalToolRef(t, "exec_command"), Args: raw(map[string]any{"argv": []string{"echo", "hi"}})},
		{Tool: approvalToolRef(t, "task_create"), Args: raw(map[string]string{"objective": "track this work"})},
	}
	for i, call := range calls {
		result, err := e.Tools().Call(t.Context(), taskID, call, Key("category-"+string(rune('a'+i))))
		if err != nil || result.State != "Succeeded" {
			t.Fatalf("call %d (%s) = %+v, %v", i, call.Tool.Name, result, err)
		}
	}
	if model.count() != len(calls) || runner.count() != 3 {
		t.Fatalf("reviewer=%d runner=%d", model.count(), runner.count())
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != len(calls) {
		t.Fatalf("reviews = %d, %v", len(reviews.Items), err)
	}
	approvals, _ := list[approvalRow](t.Context(), e, "approvals")
	if len(approvals) != 0 {
		t.Fatalf("auto review created approvals: %+v", approvals)
	}
	for i, review := range reviews.Items {
		if review.Decision != "allow" || review.ConsumedAt == nil || review.ModelID != "approval-model" {
			t.Fatalf("review %d = %+v", i, review)
		}
	}
	// Reviews must not count toward the main run's usage or call budget.
	run, err := e.Runs().Result(t.Context(), runID)
	if err != nil || run.Usage.Calls != 0 || run.Usage.InputTokens != nil {
		t.Fatalf("review usage leaked into run totals: %+v, %v", run.Usage, err)
	}
}

func TestApprovalReviewWorkspaceWriteCommandIsDeniedWithoutReview(t *testing.T) {
	fastApprovalReview(t)
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("unused")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.WorkspaceWrite, model, runner)
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.WorkspaceWrite, "run a command", nil, approvalToolRef(t, "exec_command"))
	result, err := e.Tools().Call(t.Context(), taskID, core.ToolCall{Tool: approvalToolRef(t, "exec_command"), Args: raw(map[string]any{"argv": []string{"echo", "hi"}})})
	if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != "denied" {
		t.Fatalf("workspace-write command = %+v, %v", result, err)
	}
	if model.count() != 0 || runner.count() != 0 {
		t.Fatalf("workspace-write command reached reviewer=%d runner=%d", model.count(), runner.count())
	}
	reviews, err := e.ApprovalReviews(t.Context(), runID, Page{})
	if err != nil || len(reviews.Items) != 0 {
		t.Fatalf("workspace-write denial wrote reviews: %+v, %v", reviews, err)
	}
}
