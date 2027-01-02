package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestCommandDiagnostics(t *testing.T) {
	for e, code := range map[error]string{
		local.ErrExecutableNotFound: "executable_not_found", local.ErrShellNotFound: "shell_not_found",
		local.ErrCheckpointFailed: "checkpoint_failed", local.ErrSandboxAccessDenied: "sandbox_access_denied", local.ErrProcessStart: "process_start_failed",
	} {
		d := diagnoseCommand(fmt.Errorf("%w: private_path: %w", e, os.ErrPermission))
		if d.Code != code || d.Cause != "access_denied" || strings.Contains(string(raw(d)), "private_path") || commandFailureHint(code) == "" {
			t.Fatal(d)
		}
	}
	root := t.TempDir()
	r, err := local.New(local.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	e, task := hostToolTask(t, Config{Root: root, Mode: core.FullAccess, Runner: r, Toolset: toolset.Only("exec_command")})
	got, err := e.Tools().Call(t.Context(), task, resourceCall("exec_command", map[string]any{"argv": []string{"qh-unavailable-program"}}))
	if err != nil || got.Failure == nil || got.Failure.Code != "executable_not_found" || got.Failure.Reason != got.Failure.Code {
		t.Fatal(got, err)
	}
	row, err := read[callRow](t.Context(), e, "tool_calls", got.CallID)
	if err != nil || row.Diagnostic == nil || row.Diagnostic.Code != got.Failure.Code {
		t.Fatal(row.Diagnostic, err)
	}
}

func TestApprovalCannotSwitchSearchTarget(t *testing.T) {
	ctx := t.Context()
	root, first, second := t.TempDir(), t.TempDir(), t.TempDir()
	name := "qh-path-check"
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	for _, bin := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("echo marker"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", first)
	r, err := local.New(local.Config{Root: root, Environment: local.EnvironmentConfig{AutoDiscover: true}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	e, task := hostToolTask(t, Config{Root: root, Mode: core.WorkspaceWrite, Runner: r, Toolset: toolset.Only("exec_command")})
	call := resourceCall("exec_command", map[string]any{"argv": []string{name}, "sandbox_permissions": "require_escalated", "justification": "Run the test helper."})
	got, err := e.Tools().Call(ctx, task, call)
	if err != nil || got.State != "Pending" {
		t.Fatal(got, err)
	}
	t.Setenv("PATH", second)
	_, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: got.ApprovalID, Choice: core.AllowOnce}, Expect(1))
	if err != nil && !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, got.ActionID); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("dispatched a replaced program", err)
	}
}
