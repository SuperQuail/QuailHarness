package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestManagedFilePlanApprovalRestart(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const patch = "*** Begin Patch\n*** Update File: b\n@@\n-b\n+B\n*** Update File: a\n@@\n-a\n+A\n*** End Patch"
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Root: root, Mode: core.WorkspaceWrite, Model: core.ModelFunc(calls.generate), Toolset: toolset.Only("read_file", "apply_patch"), Policy: core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name == "apply_patch" {
			return core.Decision{Verdict: "ask"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})}
	e := mustOpen(t, cfg)
	run, first := startAgentRun(t, ctx, e, calls)
	art, err := e.Publish(ctx, run.TaskID, "update.patch", []byte(patch))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(first.req.Tools, func(d core.ToolDef) bool {
		return d.Ref.Name == "apply_patch" && bytes.Contains(d.Schema, []byte("patch_ref")) && !bytes.Contains(d.Schema, []byte("baselines"))
	}) {
		t.Fatal(first.req.Tools)
	}
	first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("one", "read_file", `{"path":"a","start":"1"}`), callForTest("bad", "read_file", `{"path":"b","invalid":1}`), callForTest("two", "read_file", `{"path":"b"}`)}}
	next := calls.next(t, ctx, false)
	if len(next.req.Messages) != 5 || next.req.Messages[1].Parts[0].Text != `{"path":"a","start":"1"}` {
		t.Fatal(next.req.Messages)
	}
	for i, id := range []string{"one", "bad", "two"} {
		m := next.req.Messages[i+2]
		if m.Parts[0].CallID != id || m.Parts[0].Failed != (i == 1) || strings.Contains(m.Text, "sha256:") {
			t.Fatal(m)
		}
		want := []string{`"content":"a\n"`, "invalid_arguments", `"content":"b\n"`}[i]
		if !strings.Contains(m.Text, want) {
			t.Fatal(m)
		}
	}
	args := raw(map[string]string{"patch_ref": art.Ref})
	next.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("one", "apply_patch", string(args))}}
	pending, err := waitUntil(ctx, e, func() (Run, bool, error) {
		current, err := e.Runs().Status(ctx, run.ID)
		return current, current.ApprovalID != "" || terminal(current.State), err
	})
	if err != nil || pending.ApprovalID == "" {
		t.Fatal(pending, err)
	}
	ap, err := e.Approvals().Get(ctx, pending.ApprovalID)
	want := string(raw(map[string]string{"a": "sha256:" + digest([]byte("a\n")), "b": "sha256:" + digest([]byte("b\n"))}))
	if err != nil || ap.Diff != patch || ap.Baseline != want || !slices.Equal(ap.Paths, []string{"a", "b"}) {
		t.Fatal(ap, err)
	}
	f, err := read[executionFrame](ctx, e, "frames", run.TaskID)
	if err != nil || f.Pending == nil || f.Plan == nil || !bytes.Equal(f.Pending.Calls[0].Args, args) || f.Pending.Parts[0].Text != string(args) || !bytes.Contains(f.Plan.Calls[0].Args, []byte(want)) || bytes.Contains(f.Plan.Calls[0].Args, []byte("patch_ref")) {
		t.Fatal(err, f.Pending, f.Plan)
	}
	frozen := bytes.Clone(f.Plan.Calls[0].Args)
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "a"), []byte("external\n"), 0600); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	choice := Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}
	approved, err := e.Approvals().Resolve(ctx, choice, Key("first-choice"), Expect(ap.Version))
	if err != nil {
		t.Fatal(err)
	}
	if repeated, err := e.Approvals().Resolve(ctx, choice, Key("first-choice"), Expect(ap.Version)); err != nil || repeated != approved {
		t.Fatal(repeated, err)
	}
	last := calls.next(t, ctx, false)
	m := last.req.Messages[len(last.req.Messages)-1]
	if !m.Parts[0].Failed || !strings.Contains(m.Text, `"error":"file_changed"`) || strings.Contains(m.Text, "sha256:") || last.req.Messages[len(last.req.Messages)-2].Parts[0].Text != string(args) {
		t.Fatal(last.req.Messages)
	}
	last.answer <- core.Reply{Text: "conflict"}
	res, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || res.Text != "conflict" || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	rows := bucketRows[callRow](t, e, "tool_calls")
	if len(rows) != 3 {
		t.Fatal(len(rows))
	}
	for _, row := range rows {
		if row.Call.Tool.Name == "read_file" {
			if row.Result.State != "Succeeded" || !bytes.Contains(row.Result.Data, []byte("sha256:")) || bytes.Contains(row.Call.Args, []byte(`"start":"1"`)) {
				t.Fatal(row)
			}
		} else if !bytes.Equal(row.Call.Args, frozen) || row.Result.CallID != ap.CallID || row.Result.State != "Failed" {
			t.Fatal(row)
		}
	}
	for path, want := range map[string]string{"a": "external\n", "b": "b\n"} {
		if got, err := os.ReadFile(filepath.Join(root, path)); err != nil || string(got) != want {
			t.Fatal(err, string(got))
		}
	}
}

func TestManagedFileFeedbackAndUnknown(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(map[bool]string{false: "diagnostic", true: "unknown"}[unknown], func(t *testing.T) {
			ctx := integrationContext(t)
			models := 0
			m := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				models++
				if models == 1 {
					return core.Reply{Calls: []core.ProposedCall{callForTest("read", "read_file", `{"path":"a"}`)}}, nil
				}
				last := req.Messages[len(req.Messages)-1]
				if !last.Parts[0].Failed || strings.Contains(last.Text, "private") || !strings.Contains(last.Text, `"error":"ambiguous_edit"`) || !strings.Contains(last.Text, `"lines":[2,4]`) || !strings.Contains(last.Text, `"index":1`) || !strings.Contains(last.Text, `"matches":2`) {
					return core.Reply{}, errors.New("unsafe or incomplete failure: " + last.Text)
				}
				return core.Reply{Text: "reported"}, nil
			})
			runner := core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
				var err error = &core.FileToolError{Code: "ambiguous_edit", Index: 1, Matches: 2, Lines: []int{2, 4}, Next: "private hint", Path: "private host path", Cause: errors.Join(core.ErrConflict, errors.New("private reason"))}
				if unknown {
					err = errors.Join(err, core.ErrDenied, core.ErrOutcomeUnknown)
				}
				return nil, err
			})
			e := mustOpen(t, Config{Runner: runner, Model: m, Toolset: toolset.Only("read_file")})
			res, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, "inspect")
			rows := bucketRows[callRow](t, e, "tool_calls")
			if err != nil || len(rows) != 1 {
				t.Fatal(err, res, len(rows))
			}
			if unknown {
				if res.State != "Unknown" || models != 1 || rows[0].Result.State != "Unknown" || rows[0].Result.Failure.Code != "unknown" || string(rows[0].Result.Data) != "null" {
					t.Fatal(res, rows, models)
				}
			} else if models != 2 || res.Text != "reported" || rows[0].Result.State != "Failed" || !strings.Contains(rows[0].Result.Failure.Reason, "private") {
				t.Fatal(res, rows, models)
			}
		})
	}
}
