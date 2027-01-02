package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core/toolset"
)

func checkCWDFeedback(t *testing.T, out ToolOutput, id string) {
	t.Helper()
	var body map[string]string
	if !out.Failed || out.CallID != id || json.Unmarshal(out.Data, &body) != nil || len(body) != 8 ||
		body["phase"] != "validation" || body["retry"] != "after_correction" ||
		body["reason"] != "The command did not run. Invalid working directory." || body["error"] != "invalid_arguments" || body["tool"] != "exec_command" || body["reason_code"] != "invalid_cwd" || body["field"] != "cwd" ||
		body["next"] != "Omit cwd or use a workspace-relative directory without '..'." || strings.Contains(string(out.Data), "private") {
		t.Fatalf("unexpected feedback for %s: %s", id, out.Data)
	}
}

func TestCommandCWDModelAndHostBoundaries(t *testing.T) {
	def, _ := BuiltinTool("exec_command")
	for _, cwd := range []string{`C:\private\project`, `D:/private`, `\\host\private`, `\private`, `/private`, `..`, `./src/../private`, `src\..\private`, "  \t"} {
		args := raw(map[string]any{"argv": []string{"private-tool"}, "cwd": cwd})
		call := ProposedCall{CallID: "cmd", Tool: def.Ref, Args: args}
		got, feedback, err := PrepareToolBatch([]ToolDef{def}, []ProposedCall{call})
		if err != nil || len(feedback) != 1 || len(got) != 1 || string(got[0].Args) != string(args) {
			t.Fatalf("cwd %q was rewritten or stopped the batch: %v", cwd, err)
		}
		checkCWDFeedback(t, feedback[0], "cmd")
		if err := ValidateToolArgs(def, args); !errors.Is(err, ErrDenied) {
			t.Fatalf("host accepted cwd %q: %v", cwd, err)
		}
		if outputs, err := ValidateToolBatch([]ToolDef{def}, []ProposedCall{call}); outputs != nil || !errors.Is(err, ErrDenied) {
			t.Fatalf("strict batch accepted cwd %q: %v", cwd, err)
		}
		tc := ToolContext{Mode: FullAccess, Call: ToolCall{Tool: def.Ref, Args: args}}
		if _, err := RunBuiltin(t.Context(), authorizationRunner(t), tc, false); !errors.Is(err, ErrDenied) {
			t.Fatalf("dispatch accepted cwd %q: %v", cwd, err)
		}
	}
	for _, cwd := range []any{"", nil, 1, "private\x00dir"} {
		args := raw(map[string]any{"argv": []string{"private-tool"}, "cwd": cwd})
		_, fb, err := PrepareToolBatch([]ToolDef{def}, []ProposedCall{{CallID: "bad", Tool: def.Ref, Args: args}})
		if err != nil || len(fb) != 1 || ValidateToolArgs(def, args) == nil {
			t.Fatal(cwd, err, fb)
		}
		checkCWDFeedback(t, fb[0], "bad")
	}
	for _, args := range []string{`{"argv":["mock"]}`, `{"argv":["mock"],"cwd":"."}`, `{"argv":["mock"],"cwd":"a b/sub"}`, `{"argv":["mock"],"cwd":"a\\sub"}`} {
		got, fb, err := PrepareToolBatch([]ToolDef{def}, []ProposedCall{{CallID: "ok", Tool: def.Ref, Args: json.RawMessage(args)}})
		if err != nil || fb != nil || len(got) != 1 || string(got[0].Args) != args {
			t.Fatal(args, got, fb, err)
		}
	}
}

func TestAgentInvalidCWDSkipsSignedMixedBatch(t *testing.T) {
	calls := []ProposedCall{
		{CallID: "write", Tool: ToolRef{Name: "write_file"}, Args: json.RawMessage(`{"path":"note","content":"private text"}`)},
		{CallID: "bad", Tool: ToolRef{Name: "exec_command"}, Args: json.RawMessage(`{"argv":["private-tool"],"cwd":"..\\private","sandbox_permissions":"require_escalated","justification":"private reason"}`)},
		{CallID: "other", Tool: ToolRef{Name: "exec_command"}, Args: json.RawMessage(`{"argv":["mock"]}`)},
		{CallID: "read", Tool: ToolRef{Name: "read_file"}, Args: json.RawMessage(`{"path":"note"}`)},
	}
	steps := 0
	model := dispatchBudgetModel{window: 64000, output: 1000, ModelFunc: func(_ context.Context, req Request) (Reply, error) {
		steps++
		if steps == 1 {
			return (Reply{Calls: calls}).WithResponseReasoning(req, "budget-model", []ResponseReasoning{{ID: "signed", EncryptedContent: "opaque"}}), nil
		}
		if steps != 2 || len(req.Messages) != 2+len(calls) || !req.validProtocol("budget-model") {
			t.Fatal("unexpected model continuation", steps)
		}
		if saved := req.ResponseReasoning("budget-model", 1); len(saved) != 1 || saved[0].EncryptedContent != "opaque" {
			t.Fatal("missing signed continuation")
		}
		for i, c := range calls {
			m := req.Messages[2+i]
			if req.Messages[1].Parts[i].Text != string(c.Args) || m.Role != "tool" || len(m.Parts) != 1 || m.Parts[0].CallID != c.CallID || !m.Parts[0].Failed || strings.Contains(m.Text, "private") {
				t.Fatal("altered proposal or unsafe result", i)
			}
			if c.CallID == "bad" {
				checkCWDFeedback(t, ToolOutput{CallID: m.Parts[0].CallID, Failed: m.Parts[0].Failed, Data: json.RawMessage(m.Text)}, c.CallID)
			} else if !strings.Contains(m.Text, `"error":"batch_skipped"`) {
				t.Fatal(m)
			}
		}
		return Reply{Text: "skipped"}, nil
	}}
	runner := &workspaceProbe{verdict: "ask", Runner: RunnerFunc(func(context.Context, ToolContext) (json.RawMessage, error) {
		t.Fatal("mixed batch reached a runner")
		return nil, ErrInvalid
	})}
	a, err := NewAgent(AgentConfig{Model: model, Mode: WorkspaceWrite, Toolset: toolset.Only("exec_command", "write_file", "read_file"), Runner: runner, Policy: AuthorizeFunc(func(context.Context, ToolContext) (Decision, error) {
		t.Fatal("mixed batch reached host approval")
		return Decision{}, ErrDenied
	})})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.Run(t.Context(), "mixed batch")
	if err != nil || result.Text != "skipped" || steps != 2 || runner.checks != 0 {
		t.Fatal(err, steps, runner.checks)
	}
}

// Only a correctable proposal should take the invalid_cwd path. File escapes
// keep their existing denied receipts. A later policy veto stays terminal.
func TestAgentCWDFeedbackPreservesPermissionBoundaries(t *testing.T) {
	steps, checks := 0, 0
	model := ModelFunc(func(_ context.Context, q Request) (Reply, error) {
		steps++
		if steps == 1 {
			return agentProposal("read_file", `{"path":"../outside"}`), nil
		}
		last := q.Messages[len(q.Messages)-1]
		var receipt struct{ Error string }
		if last.Role != "tool" || !last.Parts[0].Failed || json.Unmarshal([]byte(last.Text), &receipt) != nil || receipt.Error != "denied" {
			t.Fatalf("file boundary did not return a denied receipt: %s", last.Text)
		}
		if steps == 2 {
			return agentProposal("write_file", `{"path":"../outside","content":"not written"}`), nil
		}
		return agentProposal("exec_command", `{"argv":["mock"],"cwd":"src"}`), nil
	})
	a, err := NewAgent(AgentConfig{Mode: FullAccess, MaxSteps: 4, Model: model, Runner: authorizationRunner(t),
		Toolset: toolset.Only("exec_command", "read_file", "write_file"),
		Policy: AuthorizeFunc(func(_ context.Context, tc ToolContext) (Decision, error) {
			checks++
			if tc.Call.Tool.Name != "exec_command" {
				t.Fatal("file escape reached host policy")
			}
			return Decision{Verdict: "deny"}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(t.Context(), "check limits"); !errors.Is(err, ErrDenied) || steps != 3 || checks != 1 {
		t.Fatal(err, steps, checks)
	}
}

func TestAgentCorrectsInvalidCommandCWD(t *testing.T) {
	const bad = `{"argv":["private-tool"],"cwd":"C:\\private\\project"}`
	const fixed = `{"argv":["mock-tool"],"cwd":"src"}`
	steps, checks, executions := 0, 0, 0
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		steps++
		last := req.Messages[len(req.Messages)-1]
		switch steps {
		case 1:
			return agentProposal("exec_command", bad), nil
		case 2, 3:
			if checks != 0 || executions != 0 || last.Role != "tool" || len(last.Parts) != 1 || last.Parts[0].Text != last.Text || req.Messages[len(req.Messages)-2].Parts[0].Text != bad {
				t.Fatalf("invalid proposal executed or rewritten: checks=%d executions=%d", checks, executions)
			}
			checkCWDFeedback(t, ToolOutput{CallID: last.Parts[0].CallID, Failed: last.Parts[0].Failed, Data: json.RawMessage(last.Text)}, "a")
			if steps == 2 {
				return agentProposal("exec_command", bad), nil
			}
			return agentProposal("exec_command", fixed), nil
		case 4:
			if last.Role != "tool" || last.Parts[0].Failed || last.Text != `{"state":"Exited","exit_code":0}` {
				t.Fatal(last)
			}
			return Reply{Text: "done"}, nil
		default:
			return Reply{}, ErrInvalid
		}
	})
	a, err := NewAgent(AgentConfig{Model: model, Mode: FullAccess, MaxSteps: 5, Toolset: toolset.Only("exec_command"),
		Policy: AuthorizeFunc(func(_ context.Context, tc ToolContext) (Decision, error) {
			checks++
			if string(tc.Call.Args) != fixed {
				t.Fatal("invalid command reached policy")
			}
			return Decision{Verdict: "allow"}, nil
		}),
		Runner: RunnerFunc(func(_ context.Context, tc ToolContext) (json.RawMessage, error) {
			executions++
			if string(tc.Call.Args) != fixed {
				t.Fatal("invalid command reached runner")
			}
			return json.RawMessage(`{"state":"Exited","exit_code":0}`), nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := BeginTurn(History{}, Message{Text: "use the workspace"})
	if err != nil {
		t.Fatal(err)
	}
	pause := errors.New("pause after rejected proposal")
	_, err = a.Resume(t.Context(), cp, func(saved Checkpoint) error {
		if len(saved.Outputs) == 1 && saved.Outputs[0].Failed {
			cp = saved
			return pause
		}
		return nil
	})
	if !errors.Is(err, pause) || cp.InFlight || steps != 1 || checks != 0 || executions != 0 {
		t.Fatalf("rejection did not settle: err=%v steps=%d policy=%d executions=%d", err, steps, checks, executions)
	}
	result, err := a.Resume(t.Context(), cp, nil)
	if err != nil || result.Reply.Text != "done" || steps != 4 || checks != 1 || executions != 1 {
		t.Fatal(err, steps, checks, executions)
	}
}
