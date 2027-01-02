package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestModelToolApprovalProjection(t *testing.T) {
	for _, name := range []string{"list_dir", "glob", "grep", "tool_search", "result_read", "skill_list", "skill_search", "skill_load", "ask_user", "job_list"} {
		host, ok := BuiltinTool(name)
		view := ModelTool(host)
		if !ok || view.Ref != host.Ref || !bytes.Contains(host.Schema, []byte("approval_timeout_ms")) || bytes.Contains(view.Schema, []byte("approval_timeout_ms")) {
			t.Errorf("%s: host %s, view %s", name, host.Schema, view.Schema)
		}
	}
	for _, name := range []string{"exec_command", "read_file", "read_image", "write_file", "edit_file", "apply_patch", "move_path", "delete_path", "edit_notebook"} {
		d, _ := BuiltinTool(name)
		if !bytes.Contains(ModelTool(d).Schema, []byte("approval_timeout_ms")) {
			t.Errorf("missing approval control for %s", name)
		}
	}
	d, _ := BuiltinTool("grep")
	args := json.RawMessage(`{"pattern":"x","approval_timeout_ms":10}`)
	if ValidateToolArgs(d, args) != nil || !errors.Is(ValidateToolArgs(ModelTool(d), args), ErrInvalid) {
		t.Fatal("model and host arguments must use their own schemas")
	}
}

func TestPatchOperationGuidance(t *testing.T) {
	call := agentProposal("apply_patch", `{}`).Calls[0]
	for _, body := range []string{"*** Add File: a\n+x", "*** Delete File: a", "*** Update File: a\n*** Move to: b\n@@\n-x"} {
		_, err := PatchTargets(updatePatch(body))
		out, ok := FileToolFeedback(call, err)
		var info struct{ Error, Phase, Reason, Next string }
		if !errors.Is(err, ErrDenied) || !ok || !out.Failed || json.Unmarshal(out.Data, &info) != nil ||
			info.Error != "unsupported_patch_op" || info.Phase != "validation" || !strings.Contains(info.Reason, "*** Update File:") ||
			!strings.Contains(info.Next, "write_file") || !strings.Contains(info.Next, "delete_path") || !strings.Contains(info.Next, "move_path") {
			t.Errorf("%q: %v %s", body, err, out.Data)
		}
	}
	const block = "*** Update File: a\n@@\n-x"
	_, err := PatchTargets(updatePatch(block + "\n" + block))
	out, ok := FileToolFeedback(call, err)
	if !ok || !strings.Contains(string(out.Data), "Combine all hunks") {
		t.Fatal(err, string(out.Data))
	}
	for _, anchor := range []string{"-1 +2 @@", "-3,2 +4,3 @@ function"} {
		files, err := parseLocalPatch(updatePatch("*** Update File: a\n@@ " + anchor + "\n-x\n+y"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = files[0].apply(t.Context(), []byte("x\n"))
		out, ok := FileToolFeedback(call, err)
		if !ok || !strings.Contains(string(out.Data), "patch_unified_header") || !strings.Contains(string(out.Data), "use bare @@") {
			t.Fatal(err, string(out.Data))
		}
		got, err := files[0].apply(t.Context(), []byte(anchor+"\nx\n"))
		if err != nil || string(got) != anchor+"\ny\n" {
			t.Fatalf("literal anchor: %q, %v", got, err)
		}
	}
}

func TestFileSuggestionsOnlyAcceptExactHints(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct{ name, args, hint string }{
		{"grep", `{"pattern":"["}`, "Go regular expression"},
		{"list_dir", `{"cursor":"broken"}`, "Copy next"},
	} {
		d, _ := BuiltinTool(tc.name)
		c := ProposedCall{CallID: "call", Tool: d.Ref, Args: json.RawMessage(tc.args)}
		_, err := RunLocalTool(t.Context(), root, nil, ToolCall{Tool: d.Ref, Args: c.Args})
		out, ok := FileToolFeedback(c, err)
		var issue *FileToolError
		if !ok || !errors.As(err, &issue) || !strings.Contains(string(out.Data), tc.hint) {
			t.Fatal(err, string(out.Data))
		}
		issue.Next += " PRIVATE"
		issue.Index, issue.Matches, issue.Lines = MaxToolBytes+2, MaxToolBytes+2, []int{MaxToolBytes + 2}
		out, ok = FileToolFeedback(c, issue)
		if !ok || bytes.Contains(out.Data, []byte("PRIVATE")) || bytes.Contains(out.Data, []byte(`"index"`)) || bytes.Contains(out.Data, []byte(`"lines"`)) || bytes.Contains(out.Data, []byte(`"matches"`)) {
			t.Fatal(string(out.Data))
		}
	}
}

func TestToolArgumentFormGuidance(t *testing.T) {
	for _, tc := range []struct{ name, args, hint string }{
		{"exec_command", `{}`, "exactly one of argv or command"},
		{"exec_command", `{"argv":[]}`, "nonempty argv"},
		{"exec_command", `{"command":"","shell":"bash"}`, "nonblank command"},
		{"exec_command", `{"argv":["PRIVATE"],"command":"foo","shell":"bash"}`, "exactly one of argv or command"},
		{"exec_command", `{"command":"PRIVATE"}`, "shell with command"},
		{"exec_command", `{"argv":["PRIVATE"],"shell":"sh"}`, "Omit shell"},
		{"exec_command", `{"argv":["PRIVATE"],"sandbox_permissions":"require_escalated"}`, "justification together"},
		{"exec_command", `{"argv":["PRIVATE"],"justification":"reason"}`, "justification together"},
		{"exec_command", `{"argv":["PRIVATE"],"sandbox_permissions":"require_escalated","justification":"ok","background":true}`, "background and tty"},
		{"exec_command", `{"argv":["PRIVATE"],"sandbox_permissions":"require_escalated","justification":"ok","tty":true}`, "background and tty"},
		{"tool_search", `{}`, "query or select"},
		{"tool_search", `{"query":"PRIVATE","select":{"name":"tool","version":"v1"}}`, "query or select"},
		{"apply_patch", `{"patch":"PRIVATE","patch_ref":"abc"}`, "patch or patch_ref"},
	} {
		d, _ := BuiltinTool(tc.name)
		out, err := ValidateToolBatch([]ToolDef{ModelTool(d)}, []ProposedCall{{CallID: "call", Tool: d.Ref, Args: json.RawMessage(tc.args)}})
		if err != nil || len(out) != 1 || !out[0].Failed || !strings.Contains(string(out[0].Data), tc.hint) || bytes.Contains(out[0].Data, []byte("PRIVATE")) {
			t.Errorf("%s %s: %v %v", tc.name, tc.args, err, out)
		}
	}
}

func TestStandaloneToolFailureReceipts(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{ErrDenied, "denied"}, {ErrInvalid, "invalid"}, {ErrConflict, "conflict"}, {ErrNotFound, "not_found"},
		{ErrLimit, "limit"}, {ErrBusy, "busy"}, {ErrUnsupported, "unsupported"},
		{errors.Join(ErrDenied, context.Canceled), ""}, {errors.Join(ErrInvalid, context.DeadlineExceeded), ""},
		{errors.Join(ErrConflict, ErrOutcomeUnknown), ""}, {errors.New("host failure"), ""},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			reg := NewToolRegistry()
			if err := reg.Register(echoToolForTest(), func(context.Context, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`"PRIVATE_DATA"`), errors.Join(tc.err, errors.New("PRIVATE_DETAIL"))
			}); err != nil {
				t.Fatal(err)
			}
			steps := 0
			model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
				steps++
				if steps == 1 {
					return agentProposal("echo", `{"text":"hello"}`), nil
				}
				m := req.Messages[len(req.Messages)-1]
				var info struct{ Error, Reason, Next string }
				if m.Role != "tool" || len(m.Parts) != 1 || !m.Parts[0].Failed || json.Unmarshal([]byte(m.Text), &info) != nil ||
					info.Error != tc.code || info.Reason == "" || info.Next == "" || strings.Contains(m.Text, "PRIVATE") || strings.Contains(info.Next, "file") {
					t.Fatal(m)
				}
				return Reply{Text: "done"}, nil
			})
			a, err := NewAgent(AgentConfig{Tools: reg, Model: model})
			if err != nil {
				t.Fatal(err)
			}
			reply, err := a.Run(t.Context(), "run")
			if tc.code == "" {
				if !errors.Is(err, tc.err) || steps != 1 {
					t.Fatal("expected fatal error", err, steps)
				}
			} else if err != nil || reply.Text != "done" || steps != 2 {
				t.Fatal(reply, err, steps)
			}
		})
	}
}
