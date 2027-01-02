package app

import (
	"context"
	"errors"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func finishJobDuringApproval(t *testing.T, e *Engine, runID, taskID string) {
	t.Helper()
	job := jobRow{ID: uid(), CallID: uid(), State: "Running"}
	launch := callRow{TaskID: taskID, RunID: runID, Call: core.ToolCall{Tool: approvalToolRef(t, "exec_command")},
		Result: core.ToolResult{CallID: job.CallID, State: "Succeeded"}}
	if err := e.update(t.Context(), func(tx Transaction) error {
		if err := put(tx, "tool_calls", job.CallID, launch); err != nil {
			return err
		}
		return saveJob(tx, &job, jobReply{ID: job.ID, State: "Exited"})
	}); err != nil {
		t.Fatal(err)
	}
}

func bindingTestWrite(t *testing.T) core.ToolCall {
	t.Helper()
	return core.ToolCall{Tool: approvalToolRef(t, "write_file"), Args: raw(map[string]string{
		"path": "a.txt", "content": "hello", "expected_version": "absent",
	})}
}

func TestApprovalBindingSurvivesJobCompletion(t *testing.T) {
	for _, stage := range []string{"decision", "dispatch"} {
		t.Run(stage, func(t *testing.T) {
			fastApprovalReview(t)
			ctx := t.Context()
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("write")}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, runner)
			bindApprovalModel(t, e)
			call := bindingTestWrite(t)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
			finish := func() { finishJobDuringApproval(t, e, runID, taskID) }
			if stage == "decision" {
				approvalReviewAfterDecision = finish
			} else {
				approvalReviewAfterRecord = finish
			}
			result, err := e.Tools().Call(ctx, taskID, call)
			if err != nil || result.State != "Succeeded" || reviewer.count() != 1 || runner.count() != 1 {
				t.Fatalf("call = %+v, err=%v, reviews=%d runs=%d", result, err, reviewer.count(), runner.count())
			}
			task, err := read[taskRow](ctx, e, "tasks", taskID)
			if err != nil || len(task.Inbox) != 1 || task.Inbox[0].RunID != runID {
				t.Fatalf("notification = %+v, %v", task.Inbox, err)
			}
			audit, err := e.ApprovalReviews(ctx, runID, Page{})
			if err != nil || len(audit.Items) != 1 {
				t.Fatal(audit, err)
			}
			rv := audit.Items[0]
			if rv.TaskVersion+1 != task.Version || rv.InstructionVersion != task.InstructionVersion || rv.ConsumedAt == nil || rv.FailureReason != "" || rv.StaleReason != "" {
				t.Fatalf("task version=%d review=%+v", task.Version, rv)
			}
		})
	}
}

func TestApprovalBindingKeepsOriginalAuditAcrossHistoryChange(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("write")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, runner)
	bindApprovalModel(t, e)
	call := bindingTestWrite(t)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
	approvalReviewAfterRecord = func() {
		if err := e.update(ctx, func(tx Transaction) error {
			session, err := get[sessionRow](tx, "sessions", s.ID)
			if err != nil {
				return err
			}
			session.Version++
			if err := put(tx, "sessions", session.ID, session); err != nil {
				return err
			}
			frame := executionFrame{Messages: []core.Message{{Role: "assistant", Parts: []core.Part{
				{Kind: "tool_call", Tool: call.Tool, Text: "{}", CallID: "previous"},
			}}}}
			return put(tx, "frames", taskID, frame)
		}); err != nil {
			t.Fatal(err)
		}
	}
	result, err := e.Tools().Call(ctx, taskID, call)
	if err != nil || result.State != "Succeeded" || runner.count() != 1 || reviewer.count() != 1 {
		t.Fatal(result, err)
	}
	audit, err := e.ApprovalReviews(ctx, runID, Page{})
	if err != nil || len(audit.Items) != 1 {
		t.Fatal(audit, err)
	}
	rv := audit.Items[0]
	task, err := read[taskRow](ctx, e, "tasks", taskID)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := core.BuiltinTool("write_file")
	late, err := e.approvalSnapshotNow(ctx, task, call, def)
	if err != nil || rv.SessionVersion+1 != late.SessionVersion || rv.EvidenceDigest == late.EvidenceDigest ||
		rv.EvidenceDigest != digest([]byte(reviewer.request(0).Messages[0].Text)) || rv.ConsumedAt == nil {
		t.Fatalf("audit = %+v, late evidence digest=%q, %v", rv, late.EvidenceDigest, err)
	}
}

func TestApprovalBindingTracksEffectiveReviewer(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		override, callback, stale bool
	}{
		{"global", false, false, true},
		{"host", false, true, true},
		{"overridden host", true, true, false},
		{"global switch back", false, false, true},
		{"session switch back", true, false, true},
		{"temporary override", false, false, true},
		{"same global", false, false, false},
		{"same session", true, false, false},
		{"global under override", true, false, false},
		{"global under callback", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			ctx := t.Context()
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("write")}}
			runner := &approvalCountRunner{}
			host := "review"
			cfg := Config{ModelID: "mock/demo", Mode: core.AutoApprove, Root: t.TempDir(), Runner: runner,
				Toolset: toolset.Only("write_file"), Models: ModelMap{"review": reviewer, "other": reviewer}}
			if tc.callback {
				cfg.ApprovalModelID = func() string { return host }
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{})
			bind := func(id string) {
				if _, err := e.Models().Bind(ctx, Binding{Purpose: PurposeApproval, ModelID: id}); err != nil {
					t.Fatal(err)
				}
			}
			set := func(id string) {
				if _, err := s.SetApprovalModel(ctx, id, Expect(s.Version)); err != nil {
					t.Fatal(err)
				}
			}
			bind("review")
			if tc.override {
				set("review")
			}
			call := bindingTestWrite(t)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
			approvalReviewAfterRecord = func() {
				switch tc.name {
				case "host", "overridden host":
					host = "other"
				case "global switch back":
					bind("other")
					bind("review")
				case "session switch back":
					set("other")
					set("review")
				case "temporary override":
					set("other")
					set("")
				case "same global":
					bind("review")
				case "same session":
					set("review")
				default:
					bind("other")
				}
			}
			result, err := e.Tools().Call(ctx, taskID, call)
			if err != nil || reviewer.count() != 1 {
				t.Fatal(result, err)
			}
			audit, err := e.ApprovalReviews(ctx, runID, Page{})
			if err != nil || len(audit.Items) != 1 {
				t.Fatal(audit, err)
			}
			rv := audit.Items[0]
			var wantSession, wantGlobal int64
			if tc.override {
				wantSession = 1
			} else if !tc.callback {
				wantGlobal = 1
			}
			if rv.ModelID != "review" || rv.SessionReviewerRevision != wantSession || rv.GlobalReviewerRevision != wantGlobal {
				t.Fatalf("unexpected reviewer binding %+v", rv.ApprovalBinding)
			}
			if !tc.stale {
				if result.State != "Succeeded" || runner.count() != 1 || rv.ConsumedAt == nil {
					t.Fatal(result, rv)
				}
			} else if result.State != "Denied" || runner.count() != 0 || rv.StaleReason != "approval_model_changed" || rv.ConsumedAt != nil {
				t.Fatal(result, rv)
			}
		})
	}
}

func TestApprovalBindingStoppedTaskCannotRun(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("write")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, runner)
	bindApprovalModel(t, e)
	call := bindingTestWrite(t)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
	approvalReviewAfterDecision = func() {
		if err := e.update(ctx, func(tx Transaction) error {
			task, err := get[taskRow](tx, "tasks", taskID)
			if err != nil {
				return err
			}
			task.Cancel = true
			return put(tx, "tasks", taskID, task)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Tools().Call(ctx, taskID, call); !errors.Is(err, core.ErrDenied) || runner.count() != 0 {
		t.Fatal(err, runner.count())
	}
	audit, err := e.ApprovalReviews(ctx, runID, Page{})
	if err != nil || len(audit.Items) != 1 || audit.Items[0].StaleReason != "cancelled" || audit.Items[0].ConsumedAt != nil {
		t.Fatal(audit, err)
	}
}

func TestApprovalBindingHostSpawnSurvivesJobCompletion(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("delegate")}}
	e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, &approvalCountRunner{})
	bindApprovalModel(t, e)
	runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "delegate", nil, approvalToolRef(t, "agent_spawn"))
	approvalReviewMakeMainTask(t, e, taskID)
	approvalReviewAfterRecord = func() { finishJobDuringApproval(t, e, runID, taskID) }
	child, err := e.Agents().Spawn(ctx, taskID, SpawnOptions{Task: "child task"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Agents().WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	audit, err := e.ApprovalReviews(ctx, runID, Page{})
	if err != nil || len(audit.Items) != 1 || audit.Items[0].ConsumedAt == nil || reviewer.count() != 1 {
		t.Fatal(audit, err)
	}
}

func TestApprovalBindingRejectsPolicyChangeBeforeReview(t *testing.T) {
	for _, route := range []string{"tool", "host"} {
		t.Run(route, func(t *testing.T) {
			fastApprovalReview(t)
			ctx := t.Context()
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("stale")}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, runner)
			bindApprovalModel(t, e)
			call := bindingTestWrite(t)
			_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool, approvalToolRef(t, "agent_spawn"))
			e.cfg.Policy = core.AuthorizeFunc(func(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
				_, err := e.Policy().Set(ctx, tc.Scope, core.ReadOnly)
				return core.Decision{Verdict: "allow"}, err
			})
			var err error
			if route == "host" {
				approvalReviewMakeMainTask(t, e, taskID)
				_, err = e.Agents().Spawn(ctx, taskID, SpawnOptions{Task: "child task"})
			} else {
				_, err = e.Tools().Call(ctx, taskID, call)
			}
			if !errors.Is(err, core.ErrDenied) || reviewer.count() != 0 || runner.count() != 0 || len(bucketRows[childRow](t, e, "instances")) != 0 {
				t.Fatal(err, reviewer.count(), runner.count())
			}
		})
	}
}

func TestApprovalBindingDetectsChangedProposal(t *testing.T) {
	for _, reason := range []string{"arguments_changed", "target_changed", "task_authorization_changed", "tool_changed"} {
		t.Run(reason, func(t *testing.T) {
			fastApprovalReview(t)
			ctx := t.Context()
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("write")}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, runner)
			bindApprovalModel(t, e)
			call := bindingTestWrite(t)
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
			approvalReviewAfterRecord = func() {
				if err := e.update(ctx, func(tx Transaction) error {
					switch reason {
					case "task_authorization_changed", "tool_changed":
						task, err := get[taskRow](tx, "tasks", taskID)
						if err != nil {
							return err
						}
						if reason == "tool_changed" {
							task.Tools = nil
						} else {
							task.Criteria = []string{"do not write anything"}
						}
						return put(tx, "tasks", taskID, task)
					default:
						calls, err := rows[callRow](tx, "tool_calls")
						if err != nil {
							return err
						}
						c := calls[0]
						if reason == "arguments_changed" {
							c.Call.Args = raw(map[string]string{"path": "b", "content": "changed", "expected_version": "absent"})
						} else {
							c.Call.Baseline = "replacement"
						}
						return put(tx, "tool_calls", c.Result.CallID, c)
					}
				}); err != nil {
					t.Fatal(err)
				}
			}
			res, err := e.Tools().Call(ctx, taskID, call)
			if err != nil || res.State != "Denied" || runner.count() != 0 || reviewer.count() != 1 {
				t.Fatal(res, err, runner.count(), reviewer.count())
			}
			audit, err := e.ApprovalReviews(ctx, runID, Page{})
			if err != nil || len(audit.Items) != 1 || audit.Items[0].StaleReason != reason || audit.Items[0].ConsumedAt != nil {
				t.Fatal(audit, err)
			}
		})
	}
}
