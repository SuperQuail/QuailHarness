package app

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type approvalStopRunner struct {
	workspaceTestRunner
	run core.RunnerFunc
}

func (r *approvalStopRunner) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	return r.run(ctx, tc)
}

func approvalStopPolicy(_ context.Context, tc core.ToolContext) (core.Decision, error) {
	if tc.Call.Tool.Name == "exec_command" || tc.Call.Tool.Name == "ask_user" {
		return core.Decision{Verdict: "ask"}, nil
	}
	return core.Decision{Verdict: "allow"}, nil
}

func TestStopApprovedForeground(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		child, otherEngine, restart, lost bool
	}{
		{name: "workspace"},
		{name: "child", child: true},
		{name: "other-engine", otherEngine: true},
		{name: "run-owner-restart", otherEngine: true, restart: true},
		{name: "child-lost", child: true, otherEngine: true, lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := integrationContext(t)
			started, stopped, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var dispatches atomic.Int32
			runner := &approvalStopRunner{workspaceTestRunner: workspaceTestRunner{verdict: "ask"}}
			runner.run = func(command context.Context, _ core.ToolContext) (json.RawMessage, error) {
				if dispatches.Add(1) != 1 {
					return nil, core.ErrDenied
				}
				close(started)
				select {
				case <-command.Done():
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				close(stopped)
				<-release // Process exit and acknowledgment can lag behind cancellation.
				if tc.lost {
					return nil, command.Err()
				}
				return json.RawMessage(`{"state":"Exited","exit_code":23}`), nil
			}
			calls := make(agentTestModel)
			cfg := Config{Root: t.TempDir(), Model: core.ModelFunc(calls.generate), Mode: core.WorkspaceWrite,
				Policy: core.AuthorizeFunc(approvalStopPolicy), Runner: runner,
				Toolset: toolset.Of(toolset.Commands, toolset.Delegation, toolset.ChildReport)}
			if tc.otherEngine {
				// Workspace escalation is bound to one engine. A host-approved
				// full-access command can be dispatched by another local owner.
				cfg.DataDir, cfg.Mode = t.TempDir(), core.FullAccess
			}
			e := mustOpen(t, cfg)
			approver := e
			if tc.otherEngine {
				approver = mustOpen(t, cfg)
			}
			run, parent := startAgentRun(t, ctx, e, calls)
			taskID, input := run.TaskID, parent
			var child Child
			if tc.child {
				var err error
				child, err = e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "check command"})
				if err != nil {
					t.Fatal(err)
				}
				taskID, input = child.TaskID, calls.next(t, ctx, true)
			}
			input.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("cmd", "exec_command", `{"argv":["check"]}`)}}
			approval, err := e.waitRun(ctx, run.ID, true)
			if err != nil || approval.WaitReason != "approval" {
				t.Fatal(approval, err)
			}
			ap, err := approver.Approvals().Get(ctx, approval.ApprovalID)
			if err != nil || ap.TaskID != taskID || ap.Purpose != "exec_command" {
				t.Fatal(ap, err)
			}
			resolved := make(chan error, 1)
			decision := Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}
			go func() {
				_, err := approver.Approvals().Resolve(ctx, decision, Key("approved"), Expect(ap.Version))
				resolved <- err
			}()
			select {
			case <-started:
			case err := <-resolved:
				t.Fatalf("approval returned before dispatch: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.restart {
				if err = e.Close(); err != nil {
					t.Fatal(err)
				}
				e = mustOpen(t, cfg)
				if result, err := e.Tools().Result(ctx, ap.CallID); err != nil || result.State != "Running" {
					t.Fatal("live approval executor was declared lost", result, err)
				}
			}
			interrupted := make(chan error, 1)
			if tc.child {
				go func() {
					_, err := e.Agents().Interrupt(ctx, child.ID, "stop")
					interrupted <- err
				}()
			} else {
				current, err := e.Runs().Status(ctx, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = e.Runs().Cancel(ctx, run.ID, "stop", Expect(current.Version)); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-stopped:
			case <-ctx.Done():
				t.Fatal("stop did not reach approved command")
			}
			task, err := read[taskRow](ctx, e, "tasks", taskID)
			if err != nil || terminal(task.State) || len(task.ApprovalExecutors) != 1 {
				t.Fatal("task released before the command receipt", task, err)
			}
			if tc.child {
				if !task.Cancel || parent.ctx.Err() != nil {
					t.Fatal("wrong stop target")
				}
			} else if status, err := e.Runs().Status(ctx, run.ID); err != nil || status.State != "CancelRequested" {
				t.Fatal("run released before the command receipt", status, err)
			}
			s, err := e.Sessions().Get(ctx, run.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.Send(ctx, "too early"); !errors.Is(err, core.ErrBusy) {
				t.Fatal("admitted another run before the command receipt", err)
			}
			unblock()
			select {
			case err := <-resolved:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.child {
				select {
				case err := <-interrupted:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			} else if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Cancelled" {
				t.Fatal(result, err)
			}
			task, err = read[taskRow](ctx, e, "tasks", taskID)
			if err != nil || task.State != "Cancelled" || len(task.ApprovalExecutors) != 0 {
				t.Fatal(task, err)
			}
			got, err := e.Tools().Result(ctx, ap.CallID)
			if err != nil || got.ActionID == "" {
				t.Fatal(got, err)
			}
			if tc.lost {
				if got.State != "Unknown" {
					t.Fatal("lost receipt became definitive", got)
				}
			} else {
				var cmd jobReply
				if got.State != "Succeeded" || decode(got.Data, &cmd) != nil || cmd.State != "Exited" || cmd.Exit == nil || *cmd.Exit != 23 {
					t.Fatal("confirmed exit discarded", got)
				}
			}
			if _, err = approver.Approvals().Resolve(ctx, decision, Key("approved"), Expect(ap.Version)); err != nil || dispatches.Load() != 1 {
				t.Fatal("replayed an approved command", err, dispatches.Load())
			}
			if tc.child {
				finishAgentRun(t, ctx, e, calls, run, parent, "user_stopped", "Partial")
			}
		})
	}
}

func TestStopAfterApprovedHandoff(t *testing.T) {
	for _, name := range []string{"background", "question"} {
		t.Run(name, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			runner := watchedStub{done: make(chan json.RawMessage, 1), RunnerFunc: func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
				if tc.Call.Tool.Name != "exec_command" || !tc.AllowBackground {
					t.Errorf("unexpected launch %v", tc)
				}
				return json.RawMessage(`{"state":"Running","job_id":"build","process_ref":"private-generation"}`), nil
			}}
			e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Mode: core.FullAccess,
				Runner: runner, Policy: core.AuthorizeFunc(approvalStopPolicy),
				Toolset: toolset.Of(toolset.Commands, toolset.Jobs, toolset.Questions)})
			run, parent := startAgentRun(t, ctx, e, calls)
			call := callForTest("cmd", "exec_command", `{"argv":["build"],"background":true}`)
			if name == "question" {
				call = callForTest("question", "ask_user", `{"question":"Which case?"}`)
			}
			parent.answer <- core.Reply{Calls: []core.ProposedCall{call}}
			waiting, err := e.waitRun(ctx, run.ID, true)
			if err != nil || waiting.WaitReason != "approval" {
				t.Fatal(waiting, err)
			}
			approval, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: waiting.ApprovalID, Choice: core.AllowOnce}, Expect(1))
			if err != nil {
				t.Fatal(err)
			}
			if name == "background" {
				calls.next(t, ctx, false)
			}
			status, err := e.Runs().Status(ctx, run.ID)
			if err != nil || name == "question" && status.WaitReason != "input" {
				t.Fatal(status, err)
			}
			if _, err = e.Runs().Cancel(ctx, run.ID, "stop", Expect(status.Version)); err != nil {
				t.Fatal(err)
			}
			if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Cancelled" {
				t.Fatal(res, err)
			}
			if name == "background" {
				if job, err := read[jobRow](ctx, e, "jobs", "build"); err != nil || job.State != "Running" {
					t.Fatal("run stop changed the job state", job, err)
				}
				runner.done <- json.RawMessage(`{"state":"Exited","job_id":"build","process_ref":"private-generation","exit_code":7}`)
				job, err := waitUntil(ctx, e, func() (jobRow, bool, error) {
					j, err := read[jobRow](ctx, e, "jobs", "build")
					return j, jobFinished(j.State), err
				})
				if err != nil || job.ExitCode == nil || *job.ExitCode != 7 {
					t.Fatal("lost late job exit", job, err)
				}
			} else if result, err := e.Tools().Result(ctx, approval.CallID); err != nil || result.State != "Cancelled" {
				t.Fatal("pending question survived the stop", result, err)
			}
		})
	}
}

func TestStopAfterApprovalExecutorLost(t *testing.T) {
	ctx := integrationContext(t)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(make(agentTestModel).generate)}
	e := mustOpen(t, cfg)
	peer := mustOpen(t, cfg)
	id := peer.owner.ID
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	run, err := mustCreate(t, e, SessionConfig{}).Send(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	// The run owner survived, but a different client exited after committing
	// dispatch and before supplying a receipt. Nothing may repeat this call.
	err = e.update(ctx, func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", run.TaskID)
		if err != nil {
			return err
		}
		row := callRow{RunID: run.ID, TaskID: task.ID, GrantID: grantKey("approved"),
			Effect: true, EffectState: "Dispatched", Call: resourceCall("exec_command", map[string]any{"argv": []string{"check"}}),
			Result: core.ToolResult{State: "Running", CallID: "call", ActionID: "original", ApprovalID: "approved"}}
		if err = put(tx, "tool_calls", row.Result.CallID, row); err != nil {
			return err
		}
		if err = put(tx, "grants", row.GrantID, grantRow{ID: row.GrantID, Used: 1, MaxUses: 1, TaskID: task.ID}); err != nil {
			return err
		}
		task.ApprovalExecutors = map[string]string{row.Result.CallID: id}
		return put(tx, "tasks", task.ID, task)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Cancel(ctx, run.ID, "stop", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Cancelled" {
		t.Fatal(result, err)
	}
	if call, err := e.Tools().Result(ctx, "call"); err != nil || call.State != "Unknown" || call.ActionID != "original" {
		t.Fatal("lost receipt not retained", call, err)
	}
}
