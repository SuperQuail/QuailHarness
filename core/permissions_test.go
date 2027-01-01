package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/superquail/quailharness/core/toolset"
)

const (
	readArgs  = `{"path":"a.txt"}`
	writeArgs = `{"path":"a.txt","content":"new","expected_version":"absent"}`
	cmdArgs   = `{"argv":["go","test"]}`
)

func authorizationRunner(t *testing.T) Runner {
	t.Helper()
	return RunnerFunc(func(context.Context, ToolContext) (json.RawMessage, error) {
		t.Fatal("authorization must not execute a tool")
		return nil, nil
	})
}

func TestAuthorizeToolModeMatrix(t *testing.T) {
	cases := []struct {
		name  string
		tool  string
		args  string
		allow map[AccessMode]string
	}{
		{"read", "read_file", readArgs, map[AccessMode]string{ReadOnly: "allow", WorkspaceWrite: "allow", AutoApprove: VerdictReview, FullAccess: "allow"}},
		{"write", "write_file", writeArgs, map[AccessMode]string{ReadOnly: "deny", WorkspaceWrite: "allow", AutoApprove: VerdictReview, FullAccess: "allow"}},
		{"delete", "delete_path", `{"path":"a.txt","expected_version":"v1"}`, map[AccessMode]string{ReadOnly: "deny", WorkspaceWrite: "allow", AutoApprove: VerdictReview, FullAccess: "allow"}},
		{"command", "exec_command", cmdArgs, map[AccessMode]string{ReadOnly: "deny", WorkspaceWrite: "deny", AutoApprove: VerdictReview, FullAccess: "allow"}},
		{"job input", "job_input", `{"job_id":"j","chars":"\n"}`, map[AccessMode]string{ReadOnly: "deny", WorkspaceWrite: "deny", AutoApprove: VerdictReview, FullAccess: "allow"}},
		{"job stop", "job_stop", `{"job_id":"j","reason":"stop"}`, map[AccessMode]string{ReadOnly: "deny", WorkspaceWrite: "allow", AutoApprove: VerdictReview, FullAccess: "allow"}},
		{"ask user", "ask_user", `{"question":"Which?"}`, map[AccessMode]string{ReadOnly: "allow", WorkspaceWrite: "allow", AutoApprove: VerdictReview, FullAccess: "allow"}},
		{"custom", "mcp_lookup", `{}`, map[AccessMode]string{ReadOnly: "allow", WorkspaceWrite: "allow", AutoApprove: VerdictReview, FullAccess: "allow"}},
	}
	modes := []AccessMode{ReadOnly, WorkspaceWrite, AutoApprove, FullAccess}
	for _, tc := range cases {
		for _, mode := range modes {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				runner := authorizationRunner(t)
				d, err := AuthorizeTool(t.Context(), ToolContext{
					Root: t.TempDir(), Mode: mode,
					Call: ToolCall{Tool: ToolRef{Name: tc.tool, Version: "1"}, Args: json.RawMessage(tc.args)},
				}, runner, nil)
				if err != nil {
					t.Fatal(err)
				}
				if d.Verdict != tc.allow[mode] {
					t.Fatalf("verdict = %q, want %q (%s)", d.Verdict, tc.allow[mode], d.Reason)
				}
				if d.Verdict == "ask" {
					t.Fatal("the built-in modes must not produce ask")
				}
			})
		}
	}
}

func TestAuthorizeToolHardLimitsBeforeHostPolicy(t *testing.T) {
	called := 0
	allow := AuthorizeFunc(func(context.Context, ToolContext) (Decision, error) {
		called++
		return Decision{Verdict: "allow"}, nil
	})
	runner := authorizationRunner(t)
	cases := []struct {
		name        string
		mode        AccessMode
		tool        string
		args        string
		root        string
		runner      Runner
		wantVerdict string
		wantErr     error
	}{
		{"invalid mode", "custom", "read_file", readArgs, t.TempDir(), nil, "deny", nil},
		{"path escape", WorkspaceWrite, "read_file", `{"path":"../a.txt"}`, t.TempDir(), nil, "deny", nil},
		{"path escape before review", AutoApprove, "write_file", `{"path":"../a.txt"}`, t.TempDir(), nil, "deny", nil},
		{"invalid args", FullAccess, "read_file", `{"path":`, t.TempDir(), nil, "", ErrInvalid},
		{"invalid command", FullAccess, "exec_command", `{"argv":[]}`, t.TempDir(), runner, "", ErrInvalid},
		{"command path escape", FullAccess, "exec_command", `{"argv":["go"],"cwd":"../out"}`, t.TempDir(), runner, "deny", nil},
		{"command without runner", FullAccess, "exec_command", cmdArgs, t.TempDir(), nil, "deny", nil},
		{"no workspace or runner", FullAccess, "read_file", readArgs, "", nil, "deny", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called = 0
			d, err := AuthorizeTool(t.Context(), ToolContext{
				Root: tc.root, Mode: tc.mode,
				Call: ToolCall{Tool: ToolRef{Name: tc.tool, Version: "1"}, Args: json.RawMessage(tc.args)},
			}, tc.runner, allow)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && d.Verdict != tc.wantVerdict {
				t.Fatalf("verdict = %q, want %q (%s)", d.Verdict, tc.wantVerdict, d.Reason)
			}
			if called != 0 {
				t.Fatal("the host policy was consulted before a hard limit was resolved")
			}
		})
	}
}

func TestAuthorizeToolHostPolicyCanOnlyTighten(t *testing.T) {
	cases := []struct {
		name       string
		mode       AccessMode
		tool       string
		args       string
		host       string
		want       string
		needRunner bool
	}{
		{"host deny in full access", FullAccess, "read_file", readArgs, "deny", "deny", false},
		{"host ask in full access", FullAccess, "read_file", readArgs, "ask", "ask", false},
		{"host allow cannot lift review", AutoApprove, "read_file", readArgs, "allow", VerdictReview, false},
		{"host deny beats review", AutoApprove, "read_file", readArgs, "deny", "deny", false},
		{"host ask beats review", AutoApprove, "read_file", readArgs, "ask", "ask", false},
		{"host allow cannot lift read-only", ReadOnly, "write_file", writeArgs, "allow", "deny", false},
		{"host cannot enable input", WorkspaceWrite, "job_input", `{"job_id":"j","chars":"x"}`, "allow", "deny", true},
		{"host cannot waive input review", AutoApprove, "job_input", `{"job_id":"j","chars":"x"}`, "allow", VerdictReview, true},
		{"host can deny input", FullAccess, "job_input", `{"job_id":"j","chars":"x"}`, "deny", "deny", true},
		{"host allow cannot enable commands", WorkspaceWrite, "exec_command", cmdArgs, "allow", "deny", true},
		{"host allow cannot enable read-only commands", ReadOnly, "exec_command", cmdArgs, "allow", "deny", true},
		{"host ask cannot lift read-only write", ReadOnly, "write_file", writeArgs, "ask", "deny", false},
		{"host ask cannot enable workspace commands", WorkspaceWrite, "exec_command", cmdArgs, "ask", "deny", true},
		{"host ask cannot enable read-only commands", ReadOnly, "exec_command", cmdArgs, "ask", "deny", true},
		{"host allow cannot lift delete in read-only", ReadOnly, "delete_path", `{"path":"a.txt"}`, "allow", "deny", false},
		{"host ask cannot lift delete in read-only", ReadOnly, "delete_path", `{"path":"a.txt"}`, "ask", "deny", false},
		{"unknown host verdict", FullAccess, "read_file", readArgs, VerdictReview, "deny", false},
		{"empty host verdict", FullAccess, "read_file", readArgs, "", "deny", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var runner Runner
			if tc.needRunner {
				runner = authorizationRunner(t)
			}
			policy := AuthorizeFunc(func(_ context.Context, _ ToolContext) (Decision, error) {
				return Decision{Verdict: tc.host}, nil
			})
			d, err := AuthorizeTool(t.Context(), ToolContext{
				Root: t.TempDir(), Mode: tc.mode,
				Call: ToolCall{Tool: ToolRef{Name: tc.tool, Version: "1"}, Args: json.RawMessage(tc.args)},
			}, runner, policy)
			if err != nil {
				t.Fatal(err)
			}
			if d.Verdict != tc.want {
				t.Fatalf("verdict = %q, want %q (%s)", d.Verdict, tc.want, d.Reason)
			}
		})
	}
}

func TestAuthorizeToolBaselineDenyIsFinal(t *testing.T) {
	cases := []struct {
		name       string
		mode       AccessMode
		tool       string
		args       string
		needRunner bool
	}{
		{"read-only write", ReadOnly, "write_file", writeArgs, false},
		{"read-only delete", ReadOnly, "delete_path", `{"path":"a.txt"}`, false},
		{"read-only job stop", ReadOnly, "job_stop", `{"job_id":"j","reason":"stop"}`, false},
		{"workspace command", WorkspaceWrite, "exec_command", cmdArgs, true},
		{"read-only command", ReadOnly, "exec_command", cmdArgs, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var runner Runner
			if tc.needRunner {
				runner = authorizationRunner(t)
			}
			calls := 0
			policy := AuthorizeFunc(func(context.Context, ToolContext) (Decision, error) {
				calls++
				return Decision{Verdict: "ask"}, nil
			})
			d, err := AuthorizeTool(t.Context(), ToolContext{
				Root: t.TempDir(), Mode: tc.mode,
				Call: ToolCall{Tool: ToolRef{Name: tc.tool, Version: "1"}, Args: json.RawMessage(tc.args)},
			}, runner, policy)
			if err != nil {
				t.Fatal(err)
			}
			if d.Verdict != "deny" {
				t.Fatalf("verdict = %q (%s), want deny", d.Verdict, d.Reason)
			}
			if calls != 0 {
				t.Fatalf("host policy called %d times for a baseline deny", calls)
			}
		})
	}
}

func TestAuthorizeToolHostPolicyBoundary(t *testing.T) {
	original := json.RawMessage(readArgs)
	calls := 0
	d, err := AuthorizeTool(t.Context(), ToolContext{
		Root: t.TempDir(), Mode: FullAccess,
		Call: ToolCall{Tool: ToolRef{Name: "read_file", Version: "1"}, Args: original},
	}, nil, AuthorizeFunc(func(_ context.Context, tc ToolContext) (Decision, error) {
		calls++
		tc.Call.Args[0] = '!'
		return Decision{Verdict: "allow"}, nil
	}))
	if err != nil || d.Verdict != "allow" || calls != 1 {
		t.Fatal(d, err, calls)
	}
	if string(original) != readArgs {
		t.Fatalf("host policy mutated the caller's arguments: %q", original)
	}
	sentinel := errors.New("host policy failed")
	_, err = AuthorizeTool(t.Context(), ToolContext{
		Root: t.TempDir(), Mode: FullAccess,
		Call: ToolCall{Tool: ToolRef{Name: "read_file", Version: "1"}, Args: json.RawMessage(readArgs)},
	}, nil, AuthorizeFunc(func(context.Context, ToolContext) (Decision, error) { return Decision{}, sentinel }))
	if !errors.Is(err, sentinel) {
		t.Fatalf("host policy error = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := AuthorizeTool(ctx, ToolContext{Mode: FullAccess, Call: ToolCall{Tool: ToolRef{Name: "read_file"}, Args: json.RawMessage(readArgs)}}, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v", err)
	}
}

func TestStandaloneAgentAutoApproveRequiresReview(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{"read_file", readArgs},
		{"write_file", `{"path":"a.txt","content":"new"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.name == "read_file" {
				if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			model := ModelFunc(func(context.Context, Request) (Reply, error) {
				calls++
				return agentProposal(tc.name, tc.args), nil
			})
			a, err := NewAgent(AgentConfig{Model: model, Root: root, Toolset: toolset.Editor(), Mode: AutoApprove})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.Run(t.Context(), "run"); !errors.Is(err, ErrReviewRequired) || calls != 1 {
				t.Fatalf("error = %v, model calls = %d", err, calls)
			}
			if tc.name == "write_file" {
				if _, err := os.Stat(filepath.Join(root, "a.txt")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("a reviewed write was executed")
				}
			}
		})
	}
}
