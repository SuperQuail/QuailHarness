package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestWorkspaceAbsoluteApproval(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "src")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"a.txt": []byte("needle"), ".env": []byte("hidden"), "a.png": sessionPNG(t, 1)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := local.New(local.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	cfg := Config{Root: root, Runner: r, Mode: core.AutoApprove, Toolset: toolset.Editor(), ModelID: "main-model", Model: sessionVisionModel{}}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "test"})
	var refs []core.ToolRef
	for _, name := range cfg.Toolset.Names() {
		refs = append(refs, approvalToolRef(t, name))
	}
	_, task := approvalReviewRun(t, e, s, core.AutoApprove, "inspect", nil, refs...)
	for _, c := range []core.ToolCall{
		resourceCall("list_dir", map[string]string{"path": root}),
		resourceCall("list_dir", map[string]string{"path": dir}),
		resourceCall("glob", map[string]string{"path": dir, "pattern": "*"}),
		resourceCall("grep", map[string]string{"path": dir, "pattern": "needle"}),
		resourceCall("read_image", map[string]string{"path": filepath.Join(dir, "a.png")}),
		resourceCall("read_file", map[string]string{"path": filepath.Join(dir, "a.txt")}),
	} {
		checkToolVerdict(t, e, task, c, "allow")
		result, err := e.Tools().Call(t.Context(), task, c)
		if err != nil || result.State != "Succeeded" || strings.Contains(string(result.Data), ".env") || c.Tool.Name != "read_image" && !strings.Contains(string(result.Data), "src") {
			t.Fatal(c.Tool.Name, result.State, string(result.Data), err)
		}
		row, err := read[callRow](t.Context(), e, "tool_calls", result.CallID)
		if err != nil || !row.AutomaticRead || row.CommandBinding.File.Path != "" {
			t.Fatal(row, err)
		}
	}
	checkToolVerdict(t, e, task, resourceCall("read_file", map[string]string{"path": filepath.Join(dir, ".env")}), core.VerdictReview)
	checkToolVerdict(t, e, task, resourceCall("list_dir", map[string]string{"path": root + "-other"}), "deny")
	checkToolVerdict(t, e, task, resourceCall("write_file", map[string]string{"path": filepath.Join(dir, "b"), "content": "x", "expected_version": "absent"}), core.VerdictReview)
}

func TestWorkspaceAbsoluteModelDispatch(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	path := filepath.Join(root, "note")
	if err := os.WriteFile(path, []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := local.New(local.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	calls := make(agentTestModel)
	cfg := Config{Root: root, Runner: r, Mode: core.WorkspaceWrite, Model: core.ModelFunc(calls.generate), Toolset: toolset.Only("list_dir", "read_file", "edit_file"), Policy: core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		var in struct{ Path string }
		if decode(tc.Call.Args, &in) != nil || in.Path != "." && in.Path != "note" {
			return core.Decision{Verdict: "deny"}, nil
		}
		if tc.Call.Tool.Name == "edit_file" {
			return core.Decision{Verdict: "ask"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})}
	e := mustOpen(t, cfg)
	run, turn := startAgentRun(t, ctx, e, calls)
	turn.answer <- core.Reply{Calls: []core.ProposedCall{
		callForTest("ls", "list_dir", string(raw(map[string]string{"path": root}))),
		callForTest("read", "read_file", string(raw(map[string]string{"path": path}))),
	}}
	next := calls.next(t, ctx, false)
	for _, msg := range next.req.Messages {
		if msg.Role == "tool" && (msg.Parts[0].Failed || !strings.Contains(msg.Text, "note")) {
			t.Fatal(msg)
		}
	}
	next.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("edit", "edit_file", `{"path":"note","edits":[{"old":"before","new":"after"}]}`)}}
	pending, err := waitUntil(ctx, e, func() (Run, bool, error) {
		current, err := e.Runs().Status(ctx, run.ID)
		return current, current.ApprovalID != "" || terminal(current.State), err
	})
	if err != nil || pending.ApprovalID == "" {
		t.Fatal(pending, err)
	}
	ap, err := e.Approvals().Get(ctx, pending.ApprovalID)
	if err != nil || ap.ExternalRead || !slices.Equal(ap.Paths, []string{"note"}) || ap.Baseline != "sha256:"+digest([]byte("before\n")) {
		t.Fatal(ap, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(ap.Version)); err != nil {
		t.Fatal(err)
	}
	last := calls.next(t, ctx, false)
	last.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "after\n" {
		t.Fatal(string(data), err)
	}
}
