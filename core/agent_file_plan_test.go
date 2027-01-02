package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core/toolset"
)

func TestAgentFrozenFilePlanResume(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	const write = `{"path":"note","content":"after"}`
	var step int
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		checkFileView(t, req)
		step++
		last := req.Messages[len(req.Messages)-1]
		switch step {
		case 1:
			return agentProposal("read_file", `{"path":"note"}`), nil
		case 2:
			if !strings.Contains(last.Text, `"content":"before"`) {
				t.Fatal(last)
			}
			return agentProposal("write_file", write), nil
		case 3:
			if !last.Parts[0].Failed || !strings.Contains(last.Text, `"error":"file_changed"`) {
				t.Fatal(last)
			}
			return Reply{Text: "conflict"}, nil
		}
		return Reply{}, ErrInvalid
	})
	var seen []string
	cfg := AgentConfig{Root: root, Mode: WorkspaceWrite, Model: model, Toolset: toolset.Only("read_file", "write_file"), Policy: AuthorizeFunc(func(_ context.Context, tc ToolContext) (Decision, error) {
		if tc.Call.Tool.Name == "write_file" {
			var in fileArgs
			if err := json.Unmarshal(tc.Call.Args, &in); err != nil {
				t.Fatal(err)
			}
			seen = append(seen, in.Expected)
			if len(seen) == 1 {
				return Decision{Verdict: "ask"}, nil
			}
		}
		return Decision{Verdict: "allow"}, nil
	})}
	a, err := NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cp, err := BeginTurn(History{}, Message{Text: "replace"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Resume(t.Context(), cp, func(saved Checkpoint) error { cp = saved; return nil })
	if !errors.Is(err, ErrApprovalRequired) || cp.InFlight || cp.Plan == nil || cp.Pending == nil || string(cp.Pending.Calls[0].Args) != write || cp.Pending.Parts[0].Text != write {
		t.Fatal(err, cp.Pending)
	}
	if err := os.WriteFile(path, []byte("external"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Root = t.TempDir()
	moved, err := NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = moved.Resume(t.Context(), cp, nil); !errors.Is(err, ErrConflict) {
		t.Fatal("cross-workspace resume", err)
	}
	result, err := a.Resume(t.Context(), cp, nil)
	want := revision([]byte("before"))
	if err != nil || result.Reply.Text != "conflict" || step != 3 || !slices.Equal(seen, []string{want, want}) {
		t.Fatal(err, seen, step)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "external" {
		t.Fatal(err, string(b))
	}
}

func TestAgentFilePreconditionsAndFailures(t *testing.T) {
	var v FileVersions
	v.addRange("a", "r1", 0, 1, 3)
	v.addRange("b", "r2", 0, 0, 0)
	plan := func(calls ...ProposedCall) *ToolPlan {
		t.Helper()
		defs := make([]ToolDef, len(calls))
		for i := range calls {
			d, ok := BuiltinTool(calls[i].Tool.Name)
			if !ok {
				t.Fatal(calls[i])
			}
			defs[i] = ModelTool(d)
			calls[i].Tool = d.Ref
		}
		p, err := v.PlanTools(defs, calls, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	call := func(id, name, args string) ProposedCall {
		return ProposedCall{CallID: id, Tool: ToolRef{Name: name}, Args: json.RawMessage(args)}
	}
	create := call("create", "write_file", `{"path":"c","content":"new"}`)
	p := plan(create)
	if p.Feedback != nil || !strings.Contains(string(p.Calls[0].Args), `"expected_version":"absent"`) {
		t.Fatal(p)
	}
	for _, tc := range []struct {
		c    ProposedCall
		code string
	}{
		{call("bad", "edit_file", `{"path":"c","edits":[{"old":"x","new":"y"}]}`), "read_required"},
		{call("bad", "delete_path", `{"path":"c"}`), "read_required"},
		{call("bad", "edit_notebook", `{"path":"c","cell_id":"id","action":"replace","content":"new"}`), "read_required"},
		{call("bad", "write_file", `{"path":"a","content":"new"}`), "read_required"},
		{call("bad", "write_file", `{"path":"b","content":"new","expected_version":"malicious"}`), "invalid_arguments"},
		{call("bad", "apply_patch", `{"patch_ref":"missing"}`), "denied"},
		{call("bad", "apply_patch", `{"patch":"broken"}`), "invalid_patch"},
		{call("bad", "apply_patch", `{"patch":"*** Begin Patch\n*** Update File: c\n@@\n-before\n+after\n*** End Patch"}`), "read_required"},
		{call("bad", "write_file", `{"path":"./c","content":"sibling"}`), "batch_dependency"},
	} {
		p := plan(create, tc.c)
		if len(p.Feedback) != 2 || !p.Feedback[0].Failed || !p.Feedback[1].Failed || !strings.Contains(string(p.Feedback[0].Data), "batch_skipped") || !strings.Contains(string(p.Feedback[1].Data), `"error":"`+tc.code+`"`) {
			t.Fatal(tc.c.Tool, string(tc.c.Args), p.Feedback)
		}
	}
	p = plan(call("read", "read_file", `{"path":"c"}`), call("edit", "edit_file", `{"path":"c","edits":[{"old":"x","new":"y"}]}`))
	if len(p.Feedback) != 2 || !strings.Contains(string(p.Feedback[1].Data), "read_required") {
		t.Fatal(p)
	}
	for _, c := range []ProposedCall{call("edit", "edit_file", `{"path":"a","edits":[{"old":"x","new":"y"}]}`), call("delete", "delete_path", `{"path":"a"}`), call("cell", "edit_notebook", `{"path":"a","cell_id":"01","action":"replace","content":""}`)} {
		p := plan(c)
		if p.Feedback != nil || !strings.Contains(string(p.Calls[0].Args), `"r1"`) {
			t.Fatal(c, p)
		}
	}
	patch := call("patch", "apply_patch", `{"patch":"*** Begin Patch\n*** Update File: b\n@@\n-x\n+y\n*** Update File: ./a\n@@\n-x\n+y\n*** End Patch"}`)
	p = plan(patch)
	if p.Feedback != nil || !strings.Contains(string(p.Calls[0].Args), `"baselines":{"./a":"r1","b":"r2"}`) {
		t.Fatal(p)
	}
	v.Settle(p.Calls, []ToolOutput{{CallID: "patch", Data: json.RawMessage(`{"versions":{"./a":"r3","b":"r4","other":"r5"}}`)}})
	if len(v.Files) != 2 || v.Files["a"].Version != "r3" || v.Files["a"].Full || v.Files["b"].Version != "r4" || !v.Files["b"].Full {
		t.Fatal(v.Files)
	}
}

func TestAgentFileFeedbackWhitelist(t *testing.T) {
	c := agentProposal("edit_file", `{"path":"a"}`).Calls[0]
	failure := &FileToolError{Cause: errors.Join(ErrConflict, errors.New("private host error")), Code: "ambiguous_edit", Next: "private suggestion", Path: "private host path", Index: 2, Matches: 3, Lines: []int{1, 7, 13}}
	out, ok := FileToolFeedback(c, failure)
	var body struct {
		Error, Path, Next string
		Index, Matches    int
		Lines             []int
	}
	if !ok || !out.Failed || strings.Contains(string(out.Data), "private") || json.Unmarshal(out.Data, &body) != nil || body.Error != "ambiguous_edit" || body.Path != "a" || body.Next == "" || body.Index != 2 || body.Matches != 3 || !slices.Equal(body.Lines, []int{1, 7, 13}) {
		t.Fatal(string(out.Data))
	}
	if _, ok := FileToolFeedback(c, errors.Join(failure, ErrOutcomeUnknown)); ok {
		t.Fatal("rollback error became retryable")
	}
	if _, ok := FileToolFeedback(c, errors.New("private")); ok {
		t.Fatal("host failure became tool output")
	}
	for _, name := range []string{"memory_update", "task_update", "artifact_read", "tool_search", "custom"} {
		x := json.RawMessage(`{"version":3,"expected_version":4,"baseline":"preserved"}`)
		if string(ModelToolData(name, x)) != string(x) {
			t.Fatal(name)
		}
	}
}
