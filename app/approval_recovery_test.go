package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestApprovalDenyIsFinal(t *testing.T) {
	for _, route := range []string{"tool", "host", "after_host_approval"} {
		t.Run(route, func(t *testing.T) {
			fastApprovalReview(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
				approvalEach(func(int) (core.Reply, error) {
					return core.Reply{Text: approvalJSON("deny", "high", "Unauthorized disclosure.")}, nil
				}),
			}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			call := bindingTestWrite(t)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "inspect", nil, call.Tool, approvalToolRef(t, "agent_spawn"))
			if route == "host" {
				approvalReviewMakeMainTask(t, e, taskID)
				if _, err := e.Agents().Spawn(ctx, taskID, SpawnOptions{Task: "inspect"}); !errors.Is(err, core.ErrDenied) {
					t.Fatal(err)
				}
			} else {
				if route == "after_host_approval" {
					e.cfg.Policy = core.AuthorizeFunc(askForWriteForTest)
				}
				result, err := e.Tools().Call(ctx, taskID, call, Key("proposal"))
				if route == "after_host_approval" {
					if err != nil || result.State != "Pending" || model.count() != 0 {
						t.Fatal(result, err)
					}
					if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: result.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
						t.Fatal(err)
					}
					grant, err := read[grantRow](ctx, e, "grants", grantKey(result.ApprovalID))
					if err != nil || grant.Used != 0 || grant.RevokedAt == nil {
						t.Fatal(grant, err)
					}
					result, err = e.Tools().Result(ctx, result.CallID)
				}
				if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewDeniedCode {
					t.Fatal(result, err)
				}
				var feedback map[string]string
				if decode(result.Data, &feedback) != nil || feedback["error"] != ReviewDeniedCode || feedback["risk"] != "high" {
					t.Fatal(feedback)
				}
				again, err := e.Tools().Call(ctx, taskID, call, Key("proposal"))
				if err != nil || again.CallID != result.CallID || again.State != "Denied" {
					t.Fatal(again, err)
				}
			}
			audit, err := e.ApprovalReviews(ctx, runID, Page{})
			if err != nil || len(audit.Items) != 1 || audit.Items[0].Decision != "deny" ||
				audit.Items[0].ConsumedAt != nil || audit.Items[0].FailureReason != "" {
				t.Fatal(audit, err)
			}
			pending, err := e.Approvals().Pending(ctx, s.Scope)
			if err != nil || len(pending) != 0 || model.count() != 1 || runner.count() != 0 || len(bucketRows[childRow](t, e, "instances")) != 0 {
				t.Fatal(pending, err, model.count(), runner.count())
			}
		})
	}
}

func TestApprovalRetryRechecksAuthorization(t *testing.T) {
	for _, change := range []string{"policy", "job"} {
		t.Run(change, func(t *testing.T) {
			fastApprovalReview(t)
			ctx := t.Context()
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
				approvalEach(func(int) (core.Reply, error) { return core.Reply{}, context.DeadlineExceeded }),
				approvalAllow("scoped write"),
			}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			call := bindingTestWrite(t)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
			approvalReviewSleep = func(context.Context, time.Duration) error {
				if change == "policy" {
					if _, err := e.Policy().Set(ctx, s.Scope, core.ReadOnly); err != nil {
						t.Fatal(err)
					}
				} else {
					finishJobDuringApproval(t, e, runID, taskID)
				}
				return nil
			}
			result, err := e.Tools().Call(ctx, taskID, call)
			if err != nil {
				t.Fatal(err)
			}
			if change == "job" {
				if result.State != "Succeeded" || model.count() != 2 || runner.count() != 1 {
					t.Fatal(result, model.count(), runner.count())
				}
			} else if result.State != "Denied" || model.count() != 1 || runner.count() != 0 ||
				result.Failure == nil || result.Failure.Reason != "policy_changed" {
				t.Fatal(result, model.count(), runner.count())
			}
		})
	}
}

func TestApprovalRetryUsesConcurrentReceipt(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		approvalEach(func(int) (core.Reply, error) { return core.Reply{Text: "malformed"}, nil }),
		approvalAllow("one scoped edit"),
	}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	call := bindingTestWrite(t)
	_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
	var winner core.ToolResult
	approvalReviewSleep = func(context.Context, time.Duration) error {
		var err error
		winner, err = e.Tools().Call(ctx, taskID, call, Key("same-write"))
		return err
	}
	result, err := e.Tools().Call(ctx, taskID, call, Key("same-write"))
	if err != nil || winner.State != "Succeeded" || result.CallID != winner.CallID ||
		runner.count() != 1 || model.count() != 2 {
		t.Fatal(result, winner, err, runner.count(), model.count())
	}
}

func TestApprovalCommandChangeRecordedBeforeLaunch(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("run check")}}
	root := t.TempDir()
	var prefs local.Preferences
	runner, err := local.New(local.Config{Root: root, Preferences: func() local.Preferences { return prefs }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runner.Close() })
	e := mustOpen(t, Config{Root: root, Mode: core.AutoApprove, Runner: runner, ModelID: "mock/demo",
		Models: ModelMap{"approval-model": model}, Toolset: toolset.Only("exec_command")})
	s := mustCreate(t, e, SessionConfig{Scope: "test"})
	bindApprovalModel(t, e)
	call := resourceCall("exec_command", map[string]any{"argv": []string{"qh-test-no-such-program"}})
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "run", nil, call.Tool)
	approvalReviewAfterRecord = func() { prefs.Environment.AutoDiscover = true }
	result, err := e.Tools().Call(ctx, taskID, call)
	if err != nil || result.Failure == nil || result.Failure.Reason != "target_changed" {
		t.Fatal(result, err)
	}
	audit, err := e.ApprovalReviews(ctx, runID, Page{})
	if err != nil || len(audit.Items) != 1 || audit.Items[0].StaleReason != "target_changed" || audit.Items[0].ConsumedAt != nil {
		t.Fatal(audit, err)
	}
	if _, err := runner.Reconcile(ctx, result.ActionID); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("a changed command reached the runner", err)
	}
}

func TestApprovalInvalidatedAtDispatch(t *testing.T) {
	for _, change := range []string{"inactive", "cancelled", "workspace_changed", "instruction_changed"} {
		t.Run(change, func(t *testing.T) {
			fastApprovalReview(t)
			ctx := t.Context()
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("write")}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			call := bindingTestWrite(t)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
			approvalReviewAfterRecord = func() {
				if err := e.update(ctx, func(tx Transaction) error {
					task, err := get[taskRow](tx, "tasks", taskID)
					if err != nil {
						return err
					}
					switch change {
					case "inactive":
						task.State = "Committing"
					case "cancelled":
						task.Cancel = true
					case "workspace_changed":
						task.Workspace.ID = "other"
					case "instruction_changed":
						task.InstructionVersion++
					}
					return put(tx, "tasks", taskID, task)
				}); err != nil {
					t.Fatal(err)
				}
			}
			result, err := e.Tools().Call(ctx, taskID, call)
			if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Reason != change || runner.count() != 0 {
				t.Fatal(result, err, runner.count())
			}
			audit, err := e.ApprovalReviews(ctx, runID, Page{})
			if err != nil || len(audit.Items) != 1 || audit.Items[0].StaleReason != change || audit.Items[0].ConsumedAt != nil {
				t.Fatal(audit, err)
			}
		})
	}
}

func TestApprovalJobCompletionCannotOverwriteChangedTarget(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("create file")}}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, nil)
	bindApprovalModel(t, e)
	call := bindingTestWrite(t)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "create", nil, call.Tool)
	target := filepath.Join(e.cfg.Root, "a.txt")
	approvalReviewAfterRecord = func() {
		if err := os.WriteFile(target, []byte("background output"), 0600); err != nil {
			t.Fatal(err)
		}
		finishJobDuringApproval(t, e, runID, taskID)
	}
	result, err := e.Tools().Call(ctx, taskID, call)
	if err != nil || result.Failure == nil || result.Failure.Code != "conflict" || model.count() != 1 {
		t.Fatal(result, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "background output" {
		t.Fatal(string(data), err)
	}
}
