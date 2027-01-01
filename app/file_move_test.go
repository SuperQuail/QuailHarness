package app

import (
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
	"github.com/superquail/quailharness/runner/local"
)

func TestManagedDeferredMoveRestart(t *testing.T) {
	for _, tc := range []struct{ name, source, dest, code string }{
		{"unchanged", "", "before", ""},
		{"stale", "external", "", "file_changed"},
		{"late_target", "before", "external", "destination_exists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := integrationContext(t)
			root := t.TempDir()
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(root, path), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("a", "before")
			r, err := local.New(local.Config{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { r.Close() })
			calls := make(agentTestModel)
			base := "sha256:" + digest([]byte("before"))
			const move = `{"from":"a","to":"b"}`
			cfg := Config{Root: root, DataDir: t.TempDir(), Runner: r, Mode: core.WorkspaceWrite, Toolset: toolset.Only("read_file", "tool_search", "move_path"), Model: core.ModelFunc(calls.generate), Policy: core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
				if tc.Call.Tool.Name == "move_path" {
					if tc.Call.Baseline != base || string(tc.Call.Args) != move {
						return core.Decision{}, core.ErrInvalid
					}
					return core.Decision{Verdict: "ask"}, nil
				}
				return core.Decision{Verdict: "allow"}, nil
			})}
			e := mustOpen(t, cfg)
			run, first := startAgentRun(t, ctx, e, calls)
			def, _ := core.BuiltinTool("move_path")
			hasMove := func(d core.ToolDef) bool { return d.Ref == def.Ref }
			if slices.ContainsFunc(first.req.Tools, hasMove) {
				t.Fatal("move was not deferred")
			}
			first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("load", "tool_search", `{"select":{"name":"move_path","version":"`+def.Ref.Version+`"}}`)}}
			turn := calls.next(t, ctx, false)
			i := slices.IndexFunc(turn.req.Tools, hasMove)
			if i < 0 || strings.Contains(string(turn.req.Tools[i].Schema), "overwrite") {
				t.Fatal("unsafe move definition")
			}
			turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("read", "read_file", `{"path":"a"}`)}}
			turn = calls.next(t, ctx, false)
			if m := turn.req.Messages[len(turn.req.Messages)-1]; m.Parts[0].Failed || !strings.Contains(m.Text, `"content":"before"`) || strings.Contains(m.Text, "sha256:") {
				t.Fatal(m)
			}
			turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("bad", "move_path", `{"from":"a","to":"b","overwrite":true}`)}}
			turn = calls.next(t, ctx, false)
			if m := turn.req.Messages[len(turn.req.Messages)-1]; !m.Parts[0].Failed || !strings.Contains(m.Text, `"field":"overwrite"`) {
				t.Fatal(m)
			}
			turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("move", "move_path", move)}}
			pending, err := waitUntil(ctx, e, func() (Run, bool, error) {
				s, err := e.Runs().Status(ctx, run.ID)
				return s, s.ApprovalID != "" || terminal(s.State), err
			})
			if err != nil || pending.ApprovalID == "" {
				t.Fatal(pending, err)
			}
			ap, err := e.Approvals().Get(ctx, pending.ApprovalID)
			if err != nil || ap.Baseline != base || !slices.Equal(ap.Paths, []string{"a", "b"}) {
				t.Fatal(ap, err)
			}
			f, err := read[executionFrame](ctx, e, "frames", run.TaskID)
			if err != nil || f.Plan == nil || f.Plan.MoveSources["move"] != base || f.Pending == nil || f.Pending.Parts[0].Text != move {
				t.Fatal(f.Plan, err)
			}
			if err = e.Close(); err != nil {
				t.Fatal(err)
			}
			if tc.name == "stale" {
				write("a", "external")
			}
			if tc.name == "late_target" {
				write("b", "external")
			}
			e = mustOpen(t, cfg)
			choice := Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}
			receipt, err := e.Approvals().Resolve(ctx, choice, Expect(ap.Version), Key("once"))
			if err != nil {
				t.Fatal(err)
			}
			if again, err := e.Approvals().Resolve(ctx, choice, Expect(ap.Version), Key("once")); err != nil || again != receipt {
				t.Fatal(again, err)
			}
			last := calls.next(t, ctx, false)
			m := last.req.Messages[len(last.req.Messages)-1]
			var out struct{ Error, From, To, Next string }
			if m.Parts[0].Failed != (tc.code != "") || json.Unmarshal([]byte(m.Text), &out) != nil || out.Error != tc.code || strings.Contains(m.Text, "sha256:") || tc.code != "" && out.Next == "" || tc.code == "" && (out.From != "a" || out.To != "b") {
				t.Fatal(m)
			}
			last.answer <- core.Reply{Text: "done"}
			if done, err := e.Runs().Wait(ctx, run.ID); err != nil || done.Text != "done" {
				t.Fatal(done, err)
			}
			rows := bucketRows[callRow](t, e, "tool_calls")
			if len(rows) != 3 {
				t.Fatal("duplicate dispatch", len(rows))
			}
			row, err := read[callRow](ctx, e, "tool_calls", ap.CallID)
			if err != nil || row.Call.Baseline != base || row.ModelCallID != "move" || string(row.Call.Args) != move || len(row.Receipts) != 1 {
				t.Fatal(row, err)
			}
			for name, want := range map[string]string{"a": tc.source, "b": tc.dest} {
				b, err := os.ReadFile(filepath.Join(root, name))
				if want == "" && !errors.Is(err, os.ErrNotExist) || want != "" && (err != nil || string(b) != want) {
					t.Fatal(name, want, string(b), err)
				}
			}
		})
	}
}
