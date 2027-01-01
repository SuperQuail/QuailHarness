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
	"github.com/superquail/quailharness/runner/local"
)

func TestManagedFileResultReadViews(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	content := strings.Repeat("中🦆", 5000)
	if err := os.WriteFile(filepath.Join(root, "sample"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Root: root, Mode: core.WorkspaceWrite, Model: core.ModelFunc(calls.generate), Toolset: toolset.Only("read_file", "write_file", "result_read")})
	run, turn := startAgentRun(t, ctx, e, calls)
	turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("input", "read_file", `{"path":"sample"}`)}}
	turn = calls.next(t, ctx, false)
	var ref struct {
		ID        string `json:"result_id"`
		Truncated bool
	}
	if json.Unmarshal([]byte(turn.req.Messages[2].Text), &ref) != nil || !ref.Truncated || ref.ID == "" {
		t.Fatal("no locator")
	}
	receipt, err := e.Tools().Result(ctx, ref.ID)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(receipt.Data, &fields) != nil || !bytes.Equal(fields["version"], raw("sha256:"+digest([]byte(content)))) || !bytes.Equal(fields["content"], raw(content)) {
		t.Fatal("incomplete host receipt", err)
	}
	delete(fields, "version")
	want := raw(fields)
	args := func(offset int) json.RawMessage {
		return raw(map[string]any{"result_id": ref.ID, "offset": offset, "limit": 8192})
	}
	type page struct {
		Offset, Bytes int
		Text          string
		Next          *int `json:"next_offset"`
	}
	host, err := e.Tools().Call(ctx, run.TaskID, resourceCall("result_read", map[string]any{"result_id": ref.ID, "limit": 8192}))
	var first page
	if err != nil || host.State != "Succeeded" || json.Unmarshal(host.Data, &first) != nil || first.Bytes != len(receipt.Data) || first.Next == nil || *first.Next != len(first.Text) || !bytes.HasPrefix(receipt.Data, []byte(first.Text)) {
		t.Fatal("host result_read was projected", err)
	}
	var got []byte
	for {
		turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("page", "result_read", string(args(len(got))))}}
		turn = calls.next(t, ctx, false)
		last := turn.req.Messages[len(turn.req.Messages)-1]
		var p page
		if last.Parts[0].Failed || json.Unmarshal([]byte(last.Text), &p) != nil || p.Offset != len(got) || p.Bytes != len(want) || p.Text == "" {
			t.Fatal("bad model offset", p.Offset, p.Bytes, len(got), len(want))
		}
		got = append(got, p.Text...)
		if p.Next == nil {
			break
		}
		if *p.Next != len(got) || *p.Next >= p.Bytes {
			t.Fatal("skipped or repeated bytes")
		}
	}
	if !bytes.Equal(got, want) {
		t.Fatal("model result_read lost non-version metadata or content")
	}
	turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("write", "write_file", `{"path":"sample","content":"denied"}`)}}
	turn = calls.next(t, ctx, false)
	if m := turn.req.Messages[len(turn.req.Messages)-1]; !m.Parts[0].Failed || !strings.Contains(m.Text, "read_required") {
		t.Fatal("locator granted write authority", m)
	}
	turn.answer <- core.Reply{Text: "done"}
	if done, err := e.Runs().Wait(ctx, run.ID); err != nil || done.Text != "done" {
		t.Fatal(done, err)
	}
	other, proposal := startAgentRun(t, ctx, e, calls)
	proposal.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("foreign", "result_read", string(args(0)))}}
	denied := calls.next(t, ctx, false)
	if m := denied.req.Messages[2]; !m.Parts[0].Failed || m.Text != `{"error":"denied"}` {
		t.Fatal(m)
	}
	denied.answer <- core.Reply{Text: "denied"}
	if done, err := e.Runs().Wait(ctx, other.ID); err != nil || done.Text != "denied" {
		t.Fatal(done, err)
	}
}

func TestManagedExternalReadCannotAuthorizeEdit(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	external := filepath.Join(t.TempDir(), "same")
	for _, name := range []string{external, filepath.Join(root, "same")} {
		if err := os.WriteFile(name, []byte("same bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runner, err := local.New(local.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runner.Close() })
	m := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "user" {
			return core.Reply{Calls: []core.ProposedCall{callForTest("read", "read_file", string(raw(map[string]string{"path": external, "justification": "Compare the two files."})))}}, nil
		}
		if last.Parts[0].Tool.Name == "read_file" {
			if last.Parts[0].Failed || !strings.Contains(last.Text, `"content":"same bytes"`) || strings.Contains(last.Text, "sha256:") {
				return core.Reply{}, core.ErrInvalid
			}
			return core.Reply{Calls: []core.ProposedCall{callForTest("edit", "edit_file", `{"path":"same","edits":[{"old":"bytes","new":"changed"}]}`)}}, nil
		}
		if !last.Parts[0].Failed || !strings.Contains(last.Text, "read_required") {
			return core.Reply{}, core.ErrInvalid
		}
		return core.Reply{Text: "blocked"}, nil
	})
	e := mustOpen(t, Config{Root: root, Runner: runner, Mode: core.WorkspaceWrite, Model: m, Toolset: toolset.Only("read_file", "edit_file")})
	pending, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, "compare")
	if err != nil || pending.ApprovalID == "" {
		t.Fatal(pending, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: pending.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	done, err := e.Runs().Wait(ctx, pending.RunID)
	if err != nil || done.Text != "blocked" || len(bucketRows[callRow](t, e, "tool_calls")) != 1 {
		t.Fatal(done, err)
	}
}

func TestManagedFileRefitDoesNotAuthorizeOverwrite(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note")
	text := strings.Repeat("中", 4800)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	const window, output, room = 128000, 8000, 1150
	read := callForTest("read", "read_file", `{"path":"note"}`)
	var content string
	m := dispatchBudgetModel{window: window, output: output, costTestModel: costTestModel{
		estimate: func(_ context.Context, q core.Request) (core.Usage, error) {
			if len(q.Messages) == 3 {
				n, err := projectionBatchCost(q.Messages, []core.ProposedCall{read}, 8000)
				if err != nil {
					return core.Usage{}, err
				}
				return costUsage(int64(window-output-room+n), 1, 0), nil
			}
			return costUsage(100, 1, 0), nil
		},
		ModelFunc: func(_ context.Context, q core.Request) (core.Reply, error) {
			last := q.Messages[len(q.Messages)-1]
			reply := core.Reply{Usage: costUsage(100, 1, 0)}
			switch len(q.Messages) {
			case 1:
				reply.Calls = []core.ProposedCall{read}
			case 3:
				var page struct {
					Content, Next, Version string
					Tag                    string `json:"range_tag"`
					End                    int    `json:"end_byte"`
				}
				if json.Unmarshal([]byte(last.Text), &page) != nil || page.Version != "" || len(page.Tag) != 16 || page.Next == "" || page.Content == "" || page.End != len(page.Content) || !strings.HasPrefix(text, page.Content) || page.Content == text {
					return core.Reply{}, errors.New("invalid refitted read")
				}
				content = page.Content
				reply.Calls = []core.ProposedCall{callForTest("write", "write_file", `{"path":"note","content":"no"}`)}
			case 5:
				if !last.Parts[0].Failed || !strings.Contains(last.Text, "read_required") {
					return core.Reply{}, errors.New("unseen suffix overwritten")
				}
				reply.Text = "blocked"
			default:
				return core.Reply{}, core.ErrInvalid
			}
			return reply, nil
		},
	}}
	e := mustOpen(t, Config{Root: root, Mode: core.WorkspaceWrite, Model: m, ContextWindow: window, Toolset: toolset.Only("read_file", "write_file")})
	done, err := mustCreate(t, e, SessionConfig{Budget: Budget{Tokens: 200000}}).Chat(integrationContext(t), "review")
	rows := bucketRows[callRow](t, e, "tool_calls")
	if err != nil || done.Text != "blocked" || content == "" || len(rows) != 1 || !bytes.Contains(rows[0].Result.Data, []byte(text)) {
		t.Fatal(err, done, len(rows))
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != text {
		t.Fatal("modified unread suffix", err)
	}
}

func TestManagedFileDeferredDelete(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	path := filepath.Join(root, "old")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Root: root, Mode: core.WorkspaceWrite, Toolset: toolset.Only("read_file", "delete_path", "tool_search")})
	run, first := startAgentRun(t, ctx, e, calls)
	deleteDef, _ := core.BuiltinTool("delete_path")
	if slices.ContainsFunc(first.req.Tools, func(d core.ToolDef) bool { return d.Ref == deleteDef.Ref }) {
		t.Fatal("delete not deferred")
	}
	first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("load", "tool_search", string(raw(map[string]any{"select": map[string]string{"name": "delete_path", "version": deleteDef.Ref.Version}})))}}
	read := calls.next(t, ctx, false)
	if !slices.ContainsFunc(read.req.Tools, func(d core.ToolDef) bool {
		return d.Ref == deleteDef.Ref && !bytes.Contains(d.Schema, []byte("expected_version"))
	}) {
		t.Fatal(read.req.Tools)
	}
	read.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("read", "read_file", `{"path":"old"}`)}}
	del := calls.next(t, ctx, false)
	if m := del.req.Messages[len(del.req.Messages)-1]; m.Parts[0].Failed || !strings.Contains(m.Text, `"content":"old"`) || strings.Contains(m.Text, "sha256:") {
		t.Fatal(m)
	}
	del.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("remove", "delete_path", `{"path":"old"}`)}}
	last := calls.next(t, ctx, false)
	if m := last.req.Messages[len(last.req.Messages)-1]; m.Parts[0].Failed || !strings.Contains(m.Text, `"deleted":true`) || strings.Contains(m.Text, "sha256:") {
		t.Fatal(m)
	}
	last.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.Text != "done" {
		t.Fatal(res, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
