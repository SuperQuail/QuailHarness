package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// askForWriteForTest keeps host-driven approval in tests that exercise the
// AllowOnce flow now that WorkspaceWrite allows writes without asking.
func askForWriteForTest(_ context.Context, tc core.ToolContext) (core.Decision, error) {
	if tc.Call.Tool.Name == "write_file" {
		return core.Decision{Verdict: "ask", Reason: "test write approval"}, nil
	}
	return core.Decision{Verdict: "allow"}, nil
}

func TestPolicyScopeVersionAndRevocation(t *testing.T) {
	ctx := t.Context()
	e, err := Open(ctx, Config{Mode: core.AutoApprove, Toolset: toolset.Editor(), Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	fileDef, _ := core.BuiltinTool("write_file")
	ref := fileDef.Ref
	task := taskRow{Task: Task{ID: "task", State: "Running", RunID: "run"}, Mode: core.AutoApprove, Scope: "project", Tools: []core.ToolRef{ref}}
	if err := e.update(ctx, func(tx Transaction) error { return put(tx, "tasks", task.ID, task) }); err != nil {
		t.Fatal(err)
	}
	call := core.ToolCall{Tool: ref, Args: json.RawMessage(`{"path":"a","content":"x","expected_version":"absent"}`)}
	check := func(want string) {
		t.Helper()
		d, err := e.Policy().Check(ctx, task.ID, call)
		if err != nil || d.Verdict != want {
			t.Fatalf("want %s, got %v %v", want, d, err)
		}
	}
	check(core.VerdictReview)
	if _, err := e.Policy().Set(ctx, task.Scope, core.FullAccess); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	grant, err := e.Policy().Set(ctx, task.Scope, core.WorkspaceWrite, Key("narrow"))
	if err != nil {
		t.Fatal(err)
	}
	check("allow")
	if _, err := e.Policy().Set(ctx, task.Scope, core.AutoApprove, Expect(grant.Version)); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := e.Policy().Set(ctx, task.Scope, core.ReadOnly, Expect(grant.Version+1)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := e.Policy().Revoke(ctx, grant.ID, "stop writing"); err != nil {
		t.Fatal(err)
	}
	check("deny")
	old, err := e.Policy().Set(ctx, task.Scope, core.WorkspaceWrite, Key("narrow"))
	if err != nil || old.ID != grant.ID {
		t.Fatal(err, old)
	}
	check("deny")
	task.Scope = "other"
	d, err := e.checkTool(ctx, task, call)
	if err != nil || d.Verdict != core.VerdictReview {
		t.Fatal(err, d)
	}
	task.Mode = core.ReadOnly
	d, err = e.checkTool(ctx, task, call)
	if err != nil || d.Verdict != "deny" {
		t.Fatal(err, d)
	}
}

func TestPolicyCannotBypassReadOnly(t *testing.T) {
	allow := core.AuthorizeFunc(func(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "allow"}, nil
	})
	for _, name := range []string{"exec_command", "write_file"} {
		tc := core.ToolContext{Mode: core.ReadOnly, Call: core.ToolCall{Tool: core.ToolRef{Name: name, Version: "1"}}}
		d, err := core.AuthorizeTool(t.Context(), tc, nil, allow)
		if err != nil || d.Verdict != "deny" {
			t.Fatal(name, err, d)
		}
	}
	// Managed writes enter through the App gate. A stale revision alone must
	// not account for the denial of the actual registered tool.
	for _, name := range []string{"memory_save", "memory_update", "memory_forget", "artifact_publish"} {
		def, ok := BuiltinTool(name)
		if !ok {
			t.Fatal("missing managed tool", name)
		}
		for _, ref := range []core.ToolRef{{Name: name, Version: "1"}, def.Ref} {
			tc := core.ToolContext{Mode: core.ReadOnly, Call: core.ToolCall{Tool: ref}}
			d, err := (taskRow{}).authorize(t.Context(), tc, nil, allow)
			if err != nil || d.Verdict != "deny" || ref == def.Ref && d.Reason != "read-only workspace" {
				t.Fatal(ref, err, d)
			}
		}
	}
}
