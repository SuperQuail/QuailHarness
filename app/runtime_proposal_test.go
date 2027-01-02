package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// The model delivered a well-formed response. The local call-count limit
// still stops the run, without erasing usage or misclassifying the dispatch.
func TestManagedProposalLimitPreservesUsage(t *testing.T) {
	ctx := integrationContext(t)
	var turns atomic.Int32
	model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		if turns.Add(1) != 1 {
			return core.Reply{Text: "next"}, nil
		}
		calls := make([]core.ProposedCall, 129)
		for i := range calls {
			calls[i] = callForTest(fmt.Sprint(i), "exec_command", `{"argv":["PRIVATE_argument"]}`)
		}
		return core.Reply{Calls: calls, Usage: costUsage(42, 19, 11)}, nil
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, model, nil, core.FullAccess, runner)
	result, err := s.Chat(ctx, "batch")
	if err != nil || result.State != "Failed" || result.Reason != "core: limit: more than 128 tool calls in one reply" || turns.Load() != 1 || runner.count() != 0 {
		t.Fatal(result, err, turns.Load(), runner.count())
	}
	bills, err := e.UsageRecords(ctx, result.RunID, Page{})
	if err != nil || len(bills.Items) != 1 || len(bucketRows[callRow](t, e, "tool_calls")) != 0 {
		t.Fatal(bills, err)
	}
	bill := bills.Items[0]
	if bill.Outcome != "ok" || bill.Billable == nil || !*bill.Billable || number(bill.InputTokens) != 42 || number(bill.OutputTokens) != 19 ||
		number(bill.CostMicroUSD) != 11 || result.Usage.Calls != 1 || number(result.Usage.CostMicroUSD) != 11 {
		t.Fatal(bill, result.Usage)
	}
	if next, err := s.Chat(ctx, "new request"); err != nil || next.Text != "next" || turns.Load() != 2 || runner.count() != 0 {
		t.Fatal(next, err, turns.Load(), runner.count())
	}
}

func TestManagedDenialSource(t *testing.T) {
	ctx := integrationContext(t)
	detail := fmt.Errorf("%w: provider refusal", core.ErrDenied)
	for _, cause := range []error{core.ErrDenied, detail} {
		model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{}, cause })
		e := mustOpen(t, Config{Model: model})
		_, err := e.generateTurn(ctx, taskRow{}, model, core.Request{Messages: []core.Message{{Role: "user", Text: "request"}}})
		if !errors.Is(err, core.ErrDenied) || cause == detail && err != detail || cause == core.ErrDenied && err.Error() != "core: denied: model response" {
			t.Fatal(err)
		}
	}
	// A restored move without its frozen source version must fail closed.
	move, _ := core.BuiltinTool("move_path")
	calls := []core.ProposedCall{{CallID: "move", Tool: move.Ref, Args: raw(map[string]string{"from": "a", "to": "b"})}}
	f := executionFrame{Pending: &core.Reply{Calls: calls}, Plan: &core.ToolPlan{Calls: calls}}
	e := mustOpen(t, Config{})
	err := e.processCalls(ctx, taskRow{}, &f)
	if !errors.Is(err, core.ErrDenied) || err.Error() != "core: denied: tool validation" || toolValidationError(detail) != detail {
		t.Fatal(err)
	}
}

func TestManagedInvalidFieldPrivacy(t *testing.T) {
	ctx := integrationContext(t)
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if req.Messages[len(req.Messages)-1].Role == "tool" {
			return core.Reply{Text: "done"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{callForTest("id", "grep", `{"pattern":"PRIVATE_value","PRIVATE_name":"PRIVATE_data"}`)}}, nil
	})
	e := mustOpen(t, Config{Model: model, Root: t.TempDir(), Toolset: toolset.Only("grep")})
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(ctx, "inspect")
	if err != nil || r.State != "Succeeded" {
		t.Fatal(r, err)
	}
	trace, err := e.Events().Trace(ctx, r.RunID, Page{})
	if err != nil || strings.Contains(string(raw(trace.Items)), "PRIVATE_") {
		t.Fatal("proposal key or value leaked into events", err)
	}
	activity, err := s.SessionActivity(ctx, []string{r.RunID})
	if err != nil || len(activity) != 1 || activity[0].Name != "grep" || activity[0].ErrorReason != "unknown_field" || activity[0].ErrorField != "" {
		t.Fatal(activity, err)
	}
}

// Real local sessions, model dispatch, automatic review and accounting. Only
// the model, reviewer and execution boundary are scripted.
func TestManagedContinueAfterProviderFailure(t *testing.T) {
	ctx := integrationContext(t)
	runner := &desktopShellRunner{shell: "git-bash"}
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("safe")}}
	var turns atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		step := turns.Add(1)
		last := req.Messages[len(req.Messages)-1]
		propose := func(calls ...core.ProposedCall) (core.Reply, error) {
			return core.Reply{Calls: calls, Usage: costUsage(10, 3, 7)}, nil
		}
		switch step {
		case 1:
			return propose(callForTest("original", "exec_command", `{"command":"first"}`))
		case 2:
			if last.Role != "tool" || last.Parts[0].Failed || len(runner.runs) != 1 {
				return core.Reply{}, errors.New("missing original command receipt")
			}
			return core.Reply{Usage: costUsage(12, 4, 9)}, errors.New("model provider returned an error: invalid_request")
		case 3, 6:
			if last.Role != "user" || last.Text != "继续" || strings.Contains(string(raw(req.Messages)), "PRIVATE_") {
				return core.Reply{}, errors.New("unexpected continuation input or leaked prior arguments")
			}
			cwd := `C:\PRIVATE_absolute`
			if step == 6 {
				cwd = "../PRIVATE_parent"
			}
			bad := raw(map[string]string{"command": "PRIVATE_script", "cwd": cwd})
			return propose(callForTest("sibling", "exec_command", `{"argv":["PRIVATE_sibling"]}`), callForTest("bad", "exec_command", string(bad)))
		case 4, 7:
			if len(req.Messages) < 3 || last.Role != "tool" || len(last.Parts) != 1 || !last.Parts[0].Failed || last.Parts[0].CallID != "bad" {
				return core.Reply{}, errors.New("missing invalid command feedback")
			}
			prev := req.Messages[len(req.Messages)-2]
			var issue map[string]string
			if prev.Role != "tool" || !prev.Parts[0].Failed || prev.Parts[0].CallID != "sibling" || !strings.Contains(prev.Text, "batch_skipped") ||
				json.Unmarshal([]byte(last.Text), &issue) != nil || issue["error"] != "invalid_arguments" || issue["reason_code"] != "invalid_cwd" ||
				issue["tool"] != "exec_command" || issue["field"] != "cwd" || issue["next"] == "" || strings.Contains(prev.Text+last.Text, "PRIVATE_") {
				return core.Reply{}, errors.New("invalid batch feedback")
			}
			if reviewer.count() != int(step/3) || len(runner.runs) != int(step/3) {
				return core.Reply{}, errors.New("a rejected command reached review or execution")
			}
			return propose(callForTest("corrected", "exec_command", `{"command":"fixed","cwd":"src"}`))
		case 5, 8:
			if last.Role != "tool" || last.Parts[0].Failed || last.Parts[0].CallID != "corrected" {
				return core.Reply{}, errors.New("missing corrected receipt")
			}
			return core.Reply{Text: "done", Usage: costUsage(5, 2, 3)}, nil
		case 9:
			if last.Role == "user" && last.Text == "new task" {
				return core.Reply{Text: "ready"}, nil
			}
		}
		return core.Reply{}, fmt.Errorf("unexpected dispatch %d", step)
	})
	e := mustOpen(t, Config{DataDir: t.TempDir(), Root: t.TempDir(), Mode: core.AutoApprove, Runner: runner,
		Model: model, ModelID: "main-model", Toolset: toolset.Only("exec_command"),
		Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "approval-model" {
				return reviewer, nil
			}
			return nil, core.ErrNotFound
		}),
	})
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{})
	first, err := s.Chat(ctx, "initial task")
	if err != nil || first.State != "Failed" || first.Reason != "model provider returned an error: invalid_request" || turns.Load() != 2 {
		t.Fatal(first, err, turns.Load())
	}
	bills, err := e.UsageRecords(ctx, first.RunID, Page{})
	if err != nil || len(bills.Items) != 2 || bills.Items[0].Outcome != "ok" || bills.Items[1].Outcome != "failed" || number(bills.Items[1].CostMicroUSD) != 9 {
		t.Fatal(bills, err)
	}
	previous := first.RunID
	for i := range 2 {
		row, err := read[sessionRow](ctx, e, "sessions", s.ID)
		if err != nil || row.Busy != "" || row.AccessMode != core.AutoApprove {
			t.Fatal("terminal run retained ownership or changed permissions", row.Busy, row.AccessMode, err)
		}
		res, err := s.Chat(ctx, "继续")
		if err != nil || res.RunID == previous || res.State != "Succeeded" || res.Text != "done" || res.Usage.Calls != 3 {
			t.Fatal(i, res, err)
		}
		previous = res.RunID
		bills, err = e.UsageRecords(ctx, res.RunID, Page{})
		if err != nil || len(bills.Items) != 3 || slices.ContainsFunc(bills.Items, func(b UsageRecord) bool { return b.Outcome != "ok" }) ||
			number(bills.Items[0].CostMicroUSD) != 7 || number(bills.Items[0].InputTokens) != 10 || number(bills.Items[0].OutputTokens) != 3 {
			t.Fatal(bills, err)
		}
		trace, err := e.Events().Trace(ctx, res.RunID, Page{})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, event := range trace.Items {
			if event.Kind != "model.invalid_arguments" {
				continue
			}
			n++
			var issue map[string]string
			if event.TurnID == "" || "usage/"+event.TurnID != bills.Items[0].ID || json.Unmarshal(event.Data, &issue) != nil || len(issue) != 3 ||
				issue["tool"] != "exec_command" || issue["field"] != "cwd" || issue["reason_code"] != "invalid_cwd" {
				t.Fatal("unsafe or incomplete event", string(event.Data))
			}
		}
		activity, err := s.SessionActivity(ctx, []string{res.RunID})
		if err != nil || n != 1 || len(activity) != 2 || activity[0].Name != "exec_command" || activity[0].Error != "invalid_arguments" ||
			activity[0].ErrorField != "cwd" || activity[0].ErrorReason != "invalid_cwd" || len(activity[0].Args) != 0 || activity[1].State != "Succeeded" {
			t.Fatal(n, activity, err)
		}
	}
	if next, err := s.Chat(ctx, "new task"); err != nil || next.Text != "ready" || turns.Load() != 9 {
		t.Fatal(next, err, turns.Load())
	}
	if len(runner.runs) != 3 || reviewer.count() != 3 || len(bucketRows[callRow](t, e, "tool_calls")) != 3 {
		t.Fatal(len(runner.runs), reviewer.count())
	}
	for i, tc := range runner.runs {
		var cmd struct{ Command, CWD, Shell string }
		if json.Unmarshal(tc.Call.Args, &cmd) != nil || tc.WorkspaceEscalated || tc.Mode != core.AutoApprove || cmd.Shell != "git-bash" ||
			i == 0 && cmd.Command != "first" || i > 0 && (cmd.Command != "fixed" || cmd.CWD != "src") || strings.Contains(string(raw(reviewer.request(i))), "PRIVATE_") {
			t.Fatal("unexpected command, escalation or review evidence", i, cmd)
		}
	}
}
