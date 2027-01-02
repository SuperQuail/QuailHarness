package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core/toolset"
)

type checkpointShellRunner struct {
	RunnerFunc
	shell string
}

func (r *checkpointShellRunner) CommandShell(AccessMode) string { return r.shell }

func TestBoundShellCheckpoint(t *testing.T) {
	const script = `{"command":"go version"}`
	const bound = `{"command":"go version","shell":"git-bash"}`
	var runs int
	runner := &checkpointShellRunner{shell: "git-bash", RunnerFunc: func(_ context.Context, tc ToolContext) (json.RawMessage, error) {
		runs++
		if string(tc.Call.Args) != bound {
			t.Fatal("dispatch changed shell", string(tc.Call.Args))
		}
		return json.RawMessage(`{"state":"Exited","exit_code":0}`), nil
	}}
	verdict := "ask"
	policy := AuthorizeFunc(func(_ context.Context, tc ToolContext) (Decision, error) {
		if string(tc.Call.Args) != bound {
			t.Fatal("unbound script reached policy", string(tc.Call.Args))
		}
		return Decision{Verdict: verdict}, nil
	})
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		if len(req.Messages) == 1 {
			return agentProposal("exec_command", script), nil
		}
		return Reply{Text: "done"}, nil
	})
	agent, err := NewAgent(AgentConfig{Model: model, Runner: runner, Policy: policy, Mode: FullAccess, Toolset: toolset.Only("exec_command")})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := BeginTurn(History{}, Message{Text: "check"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = agent.Resume(t.Context(), cp, func(saved Checkpoint) error { cp = saved; return nil })
	if !errors.Is(err, ErrApprovalRequired) || runs != 0 || cp.Pending == nil || string(cp.Pending.Calls[0].Args) != script {
		t.Fatal("approval changed the original proposal", cp.Pending, runs, err)
	}
	runner.shell, verdict = "pwsh", "allow"
	var restored Checkpoint
	if err = json.Unmarshal(raw(cp), &restored); err != nil {
		t.Fatal(err)
	}
	if _, err = agent.Resume(t.Context(), restored, nil); err != nil || runs != 1 {
		t.Fatal("checkpoint did not dispatch exactly once", runs, err)
	}
}

func TestBindCommandShell(t *testing.T) {
	base, _ := BuiltinTool("exec_command")
	script := json.RawMessage(`{"command":"echo 'a b' && exit 3","cwd":"sub","timeout_ms":1234,"parallel":false}`)
	for _, shell := range []string{"git-bash", "wsl", "powershell", "pwsh", "sh", "bash"} {
		def := CommandToolForShell(base, shell)
		bound, err := BindCommandShell(def, script)
		if err != nil || def.Ref != base.Ref || !strings.Contains(def.Description, "default") {
			t.Fatal(shell, def.Description, err)
		}
		var args map[string]json.RawMessage
		if json.Unmarshal(bound, &args) != nil || string(args["shell"]) != string(raw(shell)) || len(args) != 5 ||
			string(args["command"]) != string(raw("echo 'a b' && exit 3")) || string(args["cwd"]) != `"sub"` ||
			string(args["timeout_ms"]) != "1234" || string(args["parallel"]) != "false" {
			t.Fatal(shell, string(bound))
		}
		if err := ValidateToolArgs(base, bound); err != nil {
			t.Fatal(err)
		}
		for _, input := range []json.RawMessage{bound, json.RawMessage(`{ "argv" : ["go", "a b", "$HOME"] }`)} {
			got, err := BindCommandShell(def, input)
			if err != nil || !bytes.Equal(got, input) {
				t.Fatalf("rebound %s to %s: %v", input, got, err)
			}
		}
	}
	if strings.Contains(string(script), "shell") || ValidateToolArgs(base, script) == nil {
		t.Fatal("execution schema accepted an unbound script")
	}
	for _, shell := range []string{"", "none", "unknown"} {
		if _, err := BindCommandShell(CommandToolForShell(base, shell), script); err == nil {
			t.Fatalf("inferred an interpreter for %q", shell)
		}
	}
}

func TestBindCommandShellRejectsAmbiguity(t *testing.T) {
	base, _ := BuiltinTool("exec_command")
	def := CommandToolForShell(base, "git-bash")
	for _, args := range []string{
		`{}`, `{"command":" "}`, `{"command":["go","test"]}`, `{"command":"x","shell":"pwsh"}`,
		`{"command":"x","shell":"none"}`, `{"command":"x","shell":null}`, `{"argv":["x"],"command":"y"}`,
		`{"command":"x","command":"y"}`, `{"command":"x","Shell":"sh"}`, `{"command":"x","cwd":"..\\outside"}`,
		`{"command":"x","sandbox_permissions":"require_escalated"}`, `{"command":"x","justification":"outside"}`,
		`{"command":"x","tty":true,"sandbox_permissions":"require_escalated","justification":"outside"}`,
	} {
		if _, err := BindCommandShell(def, json.RawMessage(args)); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
	wsl := CommandToolForShell(base, "wsl")
	if _, err := BindCommandShell(wsl, json.RawMessage(`{"command":"pwd","background":true}`)); err == nil {
		t.Fatal("implicit WSL shell bypassed foreground restriction")
	}
	if _, err := BindCommandShell(wsl, json.RawMessage(`{"argv":["go","version"],"background":true}`)); err != nil {
		t.Fatal("script restriction leaked into argv", err)
	}
}
