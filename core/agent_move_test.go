package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core/toolset"
)

func TestAgentDeferredMove(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "a")
	if err := os.WriteFile(source, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b"), []byte("protected"), 0600); err != nil {
		t.Fatal(err)
	}
	def, _ := BuiltinTool("move_path")
	const move = `{"from":"a","to":"new"}`
	const overwrite = `{"from":"a","to":"b","overwrite":true}`
	if err := ValidateToolArgs(def, json.RawMessage(overwrite)); err != nil {
		t.Fatal("host interface changed", err)
	}
	var step, authorized int
	model := ModelFunc(func(_ context.Context, q Request) (Reply, error) {
		step++
		visible := false
		for _, d := range q.Tools {
			if d.Ref == def.Ref {
				visible = true
				if strings.Contains(string(d.Schema), "overwrite") || ValidateToolArgs(d, json.RawMessage(overwrite)) == nil {
					t.Fatal("model can overwrite", string(d.Schema))
				}
			}
		}
		if visible != (step > 1) {
			t.Fatal("unexpected move discovery", step)
		}
		last := q.Messages[len(q.Messages)-1]
		check := func(failed bool, part string) {
			t.Helper()
			if last.Role != "tool" || last.Parts[0].Failed != failed || !strings.Contains(last.Text, part) || strings.Contains(last.Text, "sha256:") {
				t.Fatal(step, last)
			}
		}
		switch step {
		case 1:
			return agentProposal("tool_search", `{"select":{"name":"move_path","version":"`+def.Ref.Version+`"}}`), nil
		case 2:
			return agentProposal("move_path", move), nil
		case 3:
			check(true, `"error":"read_required"`)
			return agentProposal("read_file", `{"path":"a"}`), nil
		case 4:
			check(false, `"content":"source"`)
			return agentProposal("move_path", overwrite), nil
		case 5:
			check(true, `"field":"overwrite"`)
			if authorized != 0 {
				t.Fatal("rejected move reached policy")
			}
			return agentProposal("move_path", move), nil
		case 6:
			check(false, `"to":"new"`)
			if q.Messages[len(q.Messages)-2].Parts[0].Text != move {
				t.Fatal("assistant proposal changed")
			}
			return Reply{Text: "done"}, nil
		}
		return Reply{}, ErrInvalid
	})
	cfg := AgentConfig{Model: model, Root: root, Mode: WorkspaceWrite, Toolset: toolset.Only("read_file", "move_path", "tool_search"), Policy: AuthorizeFunc(func(_ context.Context, tc ToolContext) (Decision, error) {
		if tc.Call.Tool.Name == "move_path" {
			authorized++
			if tc.Call.Baseline != revision([]byte("source")) || string(tc.Call.Args) != move {
				t.Fatal(tc.Call)
			}
			if authorized == 1 {
				return Decision{Verdict: "ask"}, nil
			}
		}
		return Decision{Verdict: "allow"}, nil
	})}
	a, err := NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cp, err := BeginTurn(History{}, Message{Text: "move"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Resume(t.Context(), cp, func(saved Checkpoint) error { cp = saved; return nil })
	if !errors.Is(err, ErrApprovalRequired) || cp.Plan == nil || cp.Plan.MoveSources["a"] != revision([]byte("source")) || cp.InFlight {
		t.Fatal(err, cp.Plan)
	}
	unsafe, err := cp.clone()
	if err != nil {
		t.Fatal(err)
	}
	unsafe.Plan.MoveSources = nil
	if _, err = a.Resume(t.Context(), unsafe, nil); !errors.Is(err, ErrDenied) {
		t.Fatal("missing source accepted", err)
	}
	cfg.Root = t.TempDir()
	other, err := NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.Resume(t.Context(), cp, nil); !errors.Is(err, ErrConflict) {
		t.Fatal("cross-workspace move", err)
	}
	result, err := a.Resume(t.Context(), cp, nil)
	if err != nil || result.Reply.Text != "done" || authorized != 2 || step != 6 {
		t.Fatal(result.Reply.Text, err, authorized, step)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"b": "protected", "new": "source"} {
		if b, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(b) != want {
			t.Fatal(name, string(b), err)
		}
	}
}
