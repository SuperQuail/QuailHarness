package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func matrixToolset() toolset.Set {
	return toolset.Of(toolset.Files, toolset.Edits, toolset.Commands, toolset.Tasks)
}

func matrixAllow(context.Context, core.ToolContext) (core.Decision, error) {
	return core.Decision{Verdict: "allow"}, nil
}

func matrixRunner(dispatches *atomic.Int32) core.Runner {
	return core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
		dispatches.Add(1)
		return raw(map[string]string{"stdout": "ran"}), nil
	})
}

// matrixChat drives one model-proposed tool call through a real session.
func matrixChat(t *testing.T, mode core.AccessMode, root string, call core.ToolCall) (RunResult, []callRow, []approvalRow) {
	t.Helper()
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == "tool" {
			return core.Reply{Text: "done"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{{CallID: "matrix", Tool: call.Tool, Args: call.Args}}}, nil
	})
	e := mustOpen(t, Config{Mode: mode, Root: root, Toolset: matrixToolset(), Model: model})
	done, err := mustCreate(t, e, SessionConfig{}).Chat(integrationContext(t), "matrix call")
	if err != nil {
		t.Fatal(err)
	}
	calls, err := list[callRow](t.Context(), e, "tool_calls")
	if err != nil {
		t.Fatal(err)
	}
	approvals, err := list[approvalRow](t.Context(), e, "approvals")
	if err != nil {
		t.Fatal(err)
	}
	return done, calls, approvals
}

func TestPermissionMatrixWorkspaceTools(t *testing.T) {
	read := resourceCall("read_file", map[string]any{"path": "read.txt"})
	write := resourceCall("write_file", map[string]any{"path": "written.txt", "content": "new"})
	for _, tc := range []struct {
		name      string
		mode      core.AccessMode
		call      core.ToolCall
		wantWrite bool
	}{
		{"read only reads", core.ReadOnly, read, false},
		{"workspace write reads", core.WorkspaceWrite, read, false},
		{"workspace write writes", core.WorkspaceWrite, write, true},
		{"full access writes", core.FullAccess, write, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "read.txt"), []byte("hello"), 0o600); err != nil {
				t.Fatal(err)
			}
			done, calls, approvals := matrixChat(t, tc.mode, root, tc.call)
			if done.State != "Succeeded" || done.WaitReason != "" || done.ApprovalID != "" {
				t.Fatalf("run: %+v", done)
			}
			if len(calls) != 1 || calls[0].Result.State != "Succeeded" {
				t.Fatalf("calls: %+v", calls)
			}
			if len(approvals) != 0 {
				t.Fatalf("unexpected approvals: %+v", approvals)
			}
			if tc.call.Tool.Name == "read_file" {
				if !strings.Contains(string(calls[0].Result.Data), "hello") {
					t.Fatalf("read result: %s", calls[0].Result.Data)
				}
				return
			}
			if !tc.wantWrite {
				t.Fatal("unexpected write case")
			}
			if got, err := os.ReadFile(filepath.Join(root, "written.txt")); err != nil || string(got) != "new" {
				t.Fatalf("written file: %q %v", got, err)
			}
		})
	}
}

func TestPermissionMatrixReadOnlyDeniesWrite(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	e, task := hostToolTask(t, Config{Mode: core.ReadOnly, Root: root, Toolset: matrixToolset()})
	call := resourceCall("write_file", map[string]any{"path": "denied.txt", "content": "no", "expected_version": "absent"})
	if d, err := e.Policy().Check(ctx, task, call); err != nil || d.Verdict != "deny" {
		t.Fatalf("policy check: %+v %v", d, err)
	}
	result, err := e.Tools().Call(ctx, task, call, Key("matrix-write"))
	if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != "denied" {
		t.Fatalf("write result: %+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(root, "denied.txt")); !os.IsNotExist(err) {
		t.Fatalf("read-only write reached the workspace: %v", err)
	}
	approvals, err := list[approvalRow](ctx, e, "approvals")
	if err != nil || len(approvals) != 0 {
		t.Fatalf("unexpected approvals: %+v %v", approvals, err)
	}
}

func TestPermissionMatrixWorkspaceCommandsDenied(t *testing.T) {
	for _, mode := range []core.AccessMode{core.ReadOnly, core.WorkspaceWrite} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := integrationContext(t)
			var dispatches atomic.Int32
			e, task := hostToolTask(t, Config{Mode: mode, Root: t.TempDir(), Runner: matrixRunner(&dispatches), Policy: core.AuthorizeFunc(matrixAllow), Toolset: matrixToolset()})
			call := resourceCall("exec_command", map[string]any{"argv": []string{"echo", "hi"}})
			if d, err := e.Policy().Check(ctx, task, call); err != nil || d.Verdict != "deny" {
				t.Fatalf("policy check: %+v %v", d, err)
			}
			result, err := e.Tools().Call(ctx, task, call, Key("matrix-command"))
			if err != nil || result.State != "Denied" || dispatches.Load() != 0 {
				t.Fatalf("command result: %+v %v dispatches=%d", result, err, dispatches.Load())
			}
			approvals, err := list[approvalRow](ctx, e, "approvals")
			if err != nil || len(approvals) != 0 {
				t.Fatalf("unexpected approvals: %+v %v", approvals, err)
			}
		})
	}
}

func TestPermissionMatrixFullAccessStopsAtHardLimits(t *testing.T) {
	ctx := integrationContext(t)
	var dispatches atomic.Int32
	root := t.TempDir()
	e, task := hostToolTask(t, Config{Mode: core.FullAccess, Root: root, Runner: matrixRunner(&dispatches), Policy: core.AuthorizeFunc(matrixAllow), Toolset: matrixToolset()})
	command := resourceCall("exec_command", map[string]any{"argv": []string{"echo", "hi"}})
	if result, err := e.Tools().Call(ctx, task, command, Key("matrix-command")); err != nil || result.State != "Succeeded" || dispatches.Load() != 1 {
		t.Fatalf("full access command: %+v %v dispatches=%d", result, err, dispatches.Load())
	}
	escape := resourceCall("write_file", map[string]any{"path": "../escape.txt", "content": "no", "expected_version": "absent"})
	if result, err := e.Tools().Call(ctx, task, escape, Key("matrix-escape")); err != nil || result.State != "Denied" || dispatches.Load() != 1 {
		t.Fatalf("escaped write: %+v %v dispatches=%d", result, err, dispatches.Load())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("escaped write reached the parent directory: %v", err)
	}
}

func TestPermissionMatrixAutoApproveChecksReview(t *testing.T) {
	ctx := integrationContext(t)
	var dispatches atomic.Int32
	e, task := hostToolTask(t, Config{Mode: core.AutoApprove, Root: t.TempDir(), Runner: matrixRunner(&dispatches), Policy: core.AuthorizeFunc(matrixAllow), Toolset: matrixToolset()})
	for _, call := range []core.ToolCall{
		resourceCall("read_file", map[string]any{"path": "read.txt"}),
		resourceCall("write_file", map[string]any{"path": "write.txt", "content": "x", "expected_version": "absent"}),
		resourceCall("exec_command", map[string]any{"argv": []string{"echo", "hi"}}),
		resourceCall("task_create", map[string]any{"objective": "test"}),
	} {
		if d, err := e.Policy().Check(ctx, task, call); err != nil || d.Verdict != core.VerdictReview {
			t.Fatalf("%s precheck: %+v %v", call.Tool.Name, d, err)
		}
	}
	if dispatches.Load() != 0 {
		t.Fatalf("precheck dispatched %d calls", dispatches.Load())
	}
	calls, err := list[callRow](ctx, e, "tool_calls")
	if err != nil || len(calls) != 0 {
		t.Fatalf("precheck recorded calls: %+v %v", calls, err)
	}
	approvals, err := list[approvalRow](ctx, e, "approvals")
	if err != nil || len(approvals) != 0 {
		t.Fatalf("precheck recorded approvals: %+v %v", approvals, err)
	}
}
