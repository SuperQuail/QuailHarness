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

func checkFileView(t *testing.T, req Request) {
	t.Helper()
	for _, def := range req.Tools {
		switch def.Ref.Name {
		case "write_file", "edit_file", "apply_patch", "delete_path", "edit_notebook":
			s := string(def.Schema) + def.Description
			if strings.Contains(s, "baseline") || strings.Contains(s, "expected_version") || strings.Contains(s, "sha256:") {
				t.Fatalf("host schema in request: %s", s)
			}
		}
	}
	for _, m := range req.Messages {
		if m.Role != "tool" || m.Parts[0].Failed || m.Parts[0].Tool.Name == "tool_search" {
			continue
		}
		if m.Text != m.Parts[0].Text || strings.Contains(m.Text, "sha256:") || strings.Contains(m.Text, `"version"`) || strings.Contains(m.Text, `"previous_version"`) {
			t.Fatalf("unexpected model receipt: %.256s", m.Text)
		}
	}
}

func TestAgentFileModelContractAndHistory(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note")
	if err := os.WriteFile(path, []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const read = `{"path":"note","start":"1"}`
	const edit = `{"path":"note","edits":[{"old":"before","new":"after"}]}`
	const patch = "*** Begin Patch\n*** Update File: note\n@@\n-after\n+patched\n*** End Patch"
	step := 0
	m := ModelFunc(func(_ context.Context, q Request) (Reply, error) {
		checkFileView(t, q)
		step++
		last := q.Messages[len(q.Messages)-1]
		if step > 1 && step < 6 && last.Parts[0].Failed {
			t.Fatal(last)
		}
		switch step {
		case 1:
			return agentProposal("read_file", read), nil
		case 2:
			if !strings.Contains(last.Text, `"content":"before\n"`) || q.Messages[1].Parts[0].Text != read {
				t.Fatal(q.Messages)
			}
			return agentProposal("edit_file", edit), nil
		case 3:
			if q.Messages[3].Parts[0].Text != edit {
				t.Fatal(q.Messages[3])
			}
			return agentProposal("apply_patch", string(raw(map[string]string{"patch": patch}))), nil
		case 4:
			if !strings.Contains(last.Text, `"paths":["note"]`) {
				t.Fatal(last)
			}
			return agentProposal("write_file", `{"path":"note","content":"final"}`), nil
		case 5:
			return Reply{Text: "done"}, nil
		case 6:
			// Old raw history is visible again, but carries no authority into a new task.
			return agentProposal("edit_file", edit), nil
		case 7:
			if !last.Parts[0].Failed || !strings.Contains(last.Text, `"error":"read_required"`) {
				t.Fatal(last)
			}
			return Reply{Text: "blocked"}, nil
		default:
			t.Fatal(step)
			return Reply{}, ErrInvalid
		}
	})
	var approved []string
	a, err := NewAgent(AgentConfig{Root: root, Mode: WorkspaceWrite, Toolset: toolset.Only("read_file", "write_file", "edit_file", "apply_patch"), Model: m,
		Policy: AuthorizeFunc(func(_ context.Context, tc ToolContext) (Decision, error) {
			var in fileArgs
			if err := json.Unmarshal(tc.Call.Args, &in); err != nil {
				t.Fatal(err)
			}
			switch tc.Call.Tool.Name {
			case "read_file":
				if in.Start != 1 {
					t.Fatal(in.Start)
				}
			case "edit_file":
				approved = append(approved, in.Baseline)
			case "write_file":
				approved = append(approved, in.Expected)
			case "apply_patch":
				approved = append(approved, in.Baselines["note"])
			}
			return Decision{Verdict: "allow"}, nil
		})})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.RunTurn(t.Context(), History{}, Message{Text: "update"})
	if err != nil || res.Reply.Text != "done" || !slices.Equal(approved, []string{revision([]byte("before\n")), revision([]byte("after\n")), revision([]byte("patched\n"))}) {
		t.Fatal(err, approved)
	}
	h := res.History.Messages
	if len(h) != 10 || h[1].Parts[0].Text != read || h[3].Parts[0].Text != edit || !strings.Contains(h[2].Text, approved[0]) || !strings.Contains(h[4].Text, approved[1]) || !strings.Contains(h[6].Text, approved[2]) || !strings.Contains(h[8].Text, revision([]byte("final"))) {
		t.Fatal(h)
	}
	before := string(raw(h))
	second, err := a.RunTurn(t.Context(), res.History, Message{Text: "again"})
	if err != nil || second.Reply.Text != "blocked" || before != string(raw(h)) || len(approved) != 3 {
		t.Fatal(err, second.Reply.Text, approved)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "final" {
		t.Fatal(err, string(b))
	}
}

func TestFileVersionsActualCoverage(t *testing.T) {
	read := agentProposal("read_file", `{"path":"f"}`).Calls[0]
	page := func(start int, text, version string, total int) map[string]any {
		return map[string]any{"path": "f", "version": version, "start": 1, "end": 1, "total": 1, "content": text, "start_byte": start, "end_byte": start + len(text), "total_bytes": total}
	}
	deliver := func(v *FileVersions, receipt, shown map[string]any) {
		v.Settle([]ProposedCall{read}, []ToolOutput{{CallID: read.CallID, Data: raw(receipt)}})
		text := string(ModelToolData("read_file", raw(shown)))
		v.Delivered([]Message{{Role: "tool", Text: text, Parts: []Part{{Kind: "tool_result", Text: text, CallID: read.CallID, Tool: read.Tool}}}})
	}
	for _, key := range []string{"path", "version", "content", "start_byte", "end_byte", "total_bytes"} {
		t.Run("missing_"+key, func(t *testing.T) {
			var v FileVersions
			x := page(0, "", "v", 0)
			delete(x, key)
			deliver(&v, x, x)
			if len(v.Files) != 0 {
				t.Fatal(v.Files)
			}
		})
	}
	for _, tc := range []struct {
		name         string
		raw, visible map[string]any
		bound, full  bool
	}{
		{"empty", page(0, "", "v", 0), page(0, "", "v", 0), true, true},
		{"middle_only", page(1, "xy", "v", 4), page(1, "xy", "v", 4), true, false},
		{"clipped", page(0, "abc", "v", 3), page(0, "ab", "v", 3), true, false},
		{"locator_only", page(0, "abc", "v", 3), map[string]any{"result_id": "id", "truncated": true}, false, false},
		{"offset_mismatch", page(0, "abc", "v", 3), page(1, "bc", "v", 3), false, false},
		{"wrong_size", page(0, "abc", "v", 3), page(0, "abc", "v", 5), false, false},
		{"bad_length", page(0, "abc", "v", 3), map[string]any{"path": "f", "content": "x", "start_byte": 0, "end_byte": 3, "total_bytes": 3}, false, false},
		{"truncated_all", page(0, "abc", "v", 3), map[string]any{"path": "f", "content": "abc", "start_byte": 0, "end_byte": 3, "total_bytes": 3, "truncated": true}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var v FileVersions
			deliver(&v, tc.raw, tc.visible)
			state, ok := v.Files["f"]
			if ok != tc.bound || state.Full != tc.full {
				t.Fatal(v.Files)
			}
		})
	}
	var v FileVersions
	for i, p := range []map[string]any{page(0, "ab", "old", 6), page(2, "cdef", "new", 6), page(2, "cdef", "new", 6), page(0, "a", "new", 6), page(1, "bc", "new", 6)} {
		deliver(&v, p, p)
		if v.Files["f"].Full != (i == 4) {
			t.Fatal(i, v.Files)
		}
	}
	if err := v.Bind("one", "dir", WorkspaceRef{ID: "a"}, nil); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(v.Bind("two", "dir", WorkspaceRef{ID: "a"}, nil), ErrConflict) || !errors.Is(v.Bind("one", "dir", WorkspaceRef{ID: "b"}, nil), ErrConflict) {
		t.Fatal("read ownership transferred")
	}
}

func TestAgentFileCursorBlocksPrematureOverwrite(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "f")
	original := strings.Repeat("汉🦆\\\"", 6400) + "\r\nsecond\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	var received strings.Builder
	var next string
	writes, blocked := 0, 0
	model := ModelFunc(func(_ context.Context, q Request) (Reply, error) {
		checkFileView(t, q)
		m := q.Messages[len(q.Messages)-1]
		if m.Role == "user" {
			return agentProposal("read_file", `{"path":"f"}`), nil
		}
		if m.Parts[0].Tool.Name == "read_file" {
			var p struct {
				Content, Next string
				Tag           string `json:"range_tag"`
				Start         int    `json:"start_byte"`
				End           int    `json:"end_byte"`
			}
			if m.Parts[0].Failed || json.Unmarshal([]byte(m.Text), &p) != nil || len(p.Tag) != 16 || p.Start != received.Len() || p.End <= p.Start || p.End > len(original) || p.Content != original[p.Start:p.End] {
				t.Fatalf("page %.250s", m.Text)
			}
			received.WriteString(p.Content)
			next = p.Next
			return agentProposal("write_file", `{"path":"f","content":"done"}`), nil
		}
		if received.Len() == len(original) {
			if m.Parts[0].Failed || next != "" {
				t.Fatal(m)
			}
			return Reply{Text: "done"}, nil
		}
		if !m.Parts[0].Failed || !strings.Contains(m.Text, "read_required") || next == "" || writes != 0 {
			t.Fatal(received.Len(), writes, m)
		}
		blocked++
		return agentProposal("read_file", string(raw(map[string]string{"path": "f", "cursor": next}))), nil
	})
	a, err := NewAgent(AgentConfig{Root: root, Mode: WorkspaceWrite, MaxSteps: 40, Toolset: toolset.Only("read_file", "write_file"), Model: model, Policy: AuthorizeFunc(func(_ context.Context, tc ToolContext) (Decision, error) {
		if tc.Call.Tool.Name == "write_file" {
			writes++
		}
		return Decision{Verdict: "allow"}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(t.Context(), "read in pages")
	if err != nil || res.Text != "done" || blocked < 1 || writes != 1 || received.String() != original {
		t.Fatal(err, blocked, writes, received.Len())
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "done" {
		t.Fatal(err, string(b))
	}
}
