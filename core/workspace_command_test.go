package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core/toolset"
)

const escalatedArgs = `{"argv":["go","test"],"sandbox_permissions":"require_escalated","justification":"Write to the external build cache"}`

type workspaceProbe struct {
	Runner
	verdict string
	checks  int
}

func (p *workspaceProbe) CheckWorkspaceCommand(_ context.Context, tc ToolContext) (Decision, error) {
	p.checks++
	if tc.WorkspaceEscalated {
		return Decision{}, ErrInvalid
	}
	tc.Call.Args[0] = '!'
	return Decision{Verdict: p.verdict, Reason: "sandbox"}, nil
}

func TestWorkspaceCommandPolicy(t *testing.T) {
	for _, tt := range []struct{ check, host, want, reason string }{
		{"allow", "allow", "allow", "sandbox"}, {"allow", "ask", "ask", "host"}, {"allow", "deny", "deny", "host"},
		{"ask", "allow", "ask", "sandbox"}, {"ask", "ask", "ask", "sandbox"}, {"ask", "deny", "deny", "host"},
		{"deny", "allow", "deny", "sandbox"}, {VerdictReview, "allow", "deny", ""}, {"", "ask", "deny", ""},
	} {
		tc := commandContext(cmdArgs)
		tc.Mode, tc.WorkspaceEscalated = WorkspaceWrite, true
		p := &workspaceProbe{Runner: authorizationRunner(t), verdict: tt.check}
		policy := AuthorizeFunc(func(_ context.Context, got ToolContext) (Decision, error) {
			if got.WorkspaceEscalated || string(got.Call.Args) != cmdArgs {
				t.Fatal(got)
			}
			return Decision{Verdict: tt.host, Reason: "host"}, nil
		})
		d, err := AuthorizeTool(t.Context(), tc, p, policy)
		if err != nil || d.Verdict != tt.want || tt.reason != "" && d.Reason != tt.reason || p.checks != 1 || string(tc.Call.Args) != cmdArgs {
			t.Fatal(tt, d, err, p.checks)
		}
	}
}

func TestCommandDispatchModeBoundary(t *testing.T) {
	for _, name := range []string{"exec_command", "job_input"} {
		tc := commandContext(cmdArgs)
		if name == "job_input" {
			tc.Call.Tool.Name = name
			tc.Call.Args = json.RawMessage(`{"job_id":"j","chars":"x"}`)
		}
		calls := 0
		legacy := RunnerFunc(func(context.Context, ToolContext) (json.RawMessage, error) {
			calls++
			return json.RawMessage(`{}`), nil
		})
		probe := &workspaceProbe{Runner: legacy, verdict: "allow"}
		for _, mode := range []AccessMode{ReadOnly, WorkspaceWrite, AutoApprove, FullAccess} {
			tc.Mode = mode
			for _, runner := range []Runner{legacy, probe} {
				calls = 0
				want := mode == AutoApprove || mode == FullAccess || mode == WorkspaceWrite && SupportsWorkspaceCommands(runner)
				_, err := RunBuiltin(t.Context(), runner, tc, true)
				if want && (err != nil || calls != 1) || !want && (!errors.Is(err, ErrDenied) || calls != 0) {
					t.Fatal(name, mode, err, calls)
				}
			}
		}
		if probe.checks != 1 {
			t.Fatal(name, probe.checks)
		}
		if name == "job_input" {
			tc.Mode = WorkspaceWrite
			probe.verdict = "ask"
			if d, err := AuthorizeTool(t.Context(), tc, probe, nil); err != nil || d.Verdict != "deny" {
				t.Fatal(d, err)
			}
			if _, err := RunBuiltin(t.Context(), probe, tc, true); !errors.Is(err, ErrDenied) {
				t.Fatal(err)
			}
		}
	}
}

func TestWorkspaceCommandDispatch(t *testing.T) {
	for _, tt := range []struct {
		args, verdict string
		elevated      bool
	}{
		{cmdArgs, "allow", false}, {cmdArgs, "ask", true}, {escalatedArgs, "ask", true},
		{`{"argv":["x"],"tty":true}`, "allow", false}, {`{"job_id":"j","chars":"x","process_ref":"g"}`, "allow", false},
	} {
		tc := commandContext(tt.args)
		tc.Mode, tc.WorkspaceEscalated, tc.ActionID = WorkspaceWrite, tt.elevated, "action"
		if strings.Contains(tt.args, "job_id") {
			tc.Call.Tool.Name = "job_input"
		}
		calls := 0
		p := &workspaceProbe{verdict: tt.verdict, Runner: RunnerFunc(func(_ context.Context, got ToolContext) (json.RawMessage, error) {
			calls++
			if got.WorkspaceEscalated != tt.elevated || got.AllowBackground == tt.elevated || string(got.Call.Args) != tt.args {
				t.Fatal(got)
			}
			return json.RawMessage(`{"state":"Exited","exit_code":0}`), nil
		})}
		if _, err := RunBuiltin(t.Context(), p, tc, true); err != nil || calls != 1 || p.checks != 1 {
			t.Fatal(tt, err, calls, p.checks)
		}
		tc.WorkspaceEscalated = !tt.elevated
		if _, err := RunBuiltin(t.Context(), p, tc, true); !errors.Is(err, ErrDenied) || calls != 1 {
			t.Fatal(tt, err, calls)
		}
	}
}

func TestWorkspaceCommandRejectsEscalationBypass(t *testing.T) {
	tc := commandContext(cmdArgs)
	tc.Mode, tc.WorkspaceEscalated, tc.ActionID = WorkspaceWrite, true, "action"
	p := &workspaceProbe{Runner: authorizationRunner(t), verdict: "ask"}
	reject := func(tc ToolContext, runner Runner) {
		t.Helper()
		if _, err := RunBuiltin(t.Context(), runner, tc, true); err == nil {
			t.Fatal(tc)
		}
	}
	for _, edit := range []func(*ToolContext){
		func(c *ToolContext) { c.ActionID = " " }, func(c *ToolContext) { c.CallID = "" },
		func(c *ToolContext) { c.Call.Args = json.RawMessage(`{"argv":["x"],"tty":true}`) },
		func(c *ToolContext) { c.Call.Args = json.RawMessage(`{"argv":["x"],"background":true}`) },
		func(c *ToolContext) {
			c.Call.Tool.Name = "job_input"
			c.Call.Args = json.RawMessage(`{"job_id":"j","chars":"x"}`)
		},
		func(c *ToolContext) { c.Call.Tool.Name = "read_file"; c.Call.Args = json.RawMessage(readArgs) },
	} {
		c := tc
		edit(&c)
		reject(c, p)
	}
	for _, mode := range []AccessMode{ReadOnly, FullAccess, AutoApprove, "unknown"} {
		c := tc
		c.Mode = mode
		reject(c, p)
		c.WorkspaceEscalated = false
		c.Call.Args = json.RawMessage(escalatedArgs)
		reject(c, p)
		if d, err := AuthorizeTool(t.Context(), c, p, nil); err != nil || d.Verdict != "deny" {
			t.Fatal(mode, d, err)
		}
	}
	tc.WorkspaceEscalated = false
	reject(tc, p.Runner)
	for _, p.verdict = range []string{"deny", "unknown", VerdictReview} {
		reject(tc, p)
	}
	p.verdict = "allow"
	tc.Call.Args = json.RawMessage(escalatedArgs)
	reject(tc, p)
	if d, err := AuthorizeTool(t.Context(), tc, p, nil); err != nil || d.Verdict != "deny" {
		t.Fatal(d, err)
	}
	tc.Call.Args = json.RawMessage(strings.Replace(escalatedArgs, `"argv"`, `"cwd":"../out","argv"`, 1))
	if d, err := AuthorizeTool(t.Context(), tc, p, nil); err != nil || d.Verdict != "deny" {
		t.Fatal(d, err)
	}
	reject(tc, p)
	var forged ToolContext
	if json.Unmarshal([]byte(`{"WorkspaceEscalated":true,"workspace_escalated":true}`), &forged) != nil || forged.WorkspaceEscalated {
		t.Fatal(forged)
	}
}

func TestWorkspaceEscalationSchema(t *testing.T) {
	def, _ := BuiltinTool("exec_command")
	p := &workspaceProbe{Runner: authorizationRunner(t)}
	for _, mode := range []AccessMode{ReadOnly, WorkspaceWrite, AutoApprove, FullAccess} {
		for _, runner := range []Runner{p, p.Runner, nil} {
			visible := CommandToolForMode(def, mode, runner)
			want := mode == WorkspaceWrite && runner == p
			if err := ValidateToolArgs(visible, json.RawMessage(cmdArgs)); err != nil {
				t.Fatal(err)
			}
			if err := ValidateToolArgs(visible, json.RawMessage(escalatedArgs)); (err == nil) != want {
				t.Fatal(mode, want, err)
			}
			for _, key := range []string{"sandbox_permissions", "justification", "dependentRequired", `"then"`, `"if"`} {
				if strings.Contains(string(visible.Schema), key) != want {
					t.Fatal(mode, key)
				}
			}
			if strings.Contains(visible.Description, "require_escalated") != want {
				t.Fatal(visible.Description)
			}
		}
	}
	for _, extra := range []string{`"WorkspaceEscalated":true`, `"workspace_escalated":true`, `"sandbox_permissions":"require_escalated"`, `"justification":"why"`, `"sandbox_permissions":"other","justification":"why"`, `"sandbox_permissions":"require_escalated","justification":" \t"`, `"sandbox_permissions":"require_escalated","justification":"..."`, `"sandbox_permissions":"require_escalated","justification":"why","tty":true`, `"sandbox_permissions":"require_escalated","justification":"why","background":true`} {
		args := `{"argv":["x"],` + extra + `}`
		if err := ValidateToolArgs(def, json.RawMessage(args)); err == nil {
			t.Fatal(args)
		}
	}
}

func TestStandaloneWorkspaceCommands(t *testing.T) {
	for _, tt := range []struct {
		args, verdict string
		want          error
		runs          int
	}{
		{cmdArgs, "allow", nil, 1}, {cmdArgs, "ask", ErrApprovalRequired, 0}, {escalatedArgs, "ask", ErrApprovalRequired, 0}, {cmdArgs, "deny", ErrDenied, 0},
	} {
		runs := 0
		p := &workspaceProbe{verdict: tt.verdict, Runner: RunnerFunc(func(_ context.Context, tc ToolContext) (json.RawMessage, error) {
			runs++
			if tc.WorkspaceEscalated || tc.AllowBackground {
				t.Fatal(tc)
			}
			return json.RawMessage(`{"state":"Exited","exit_code":0}`), nil
		})}
		cfg := AgentConfig{Mode: WorkspaceWrite, Toolset: toolset.Only("exec_command"), Runner: p, Model: ModelFunc(func(_ context.Context, req Request) (Reply, error) {
			if len(req.Tools) != 1 || !strings.Contains(string(req.Tools[0].Schema), "sandbox_permissions") || strings.Contains(string(req.Tools[0].Schema), `"tty"`) {
				t.Fatal(req.Tools)
			}
			if len(req.Messages) == 1 {
				return agentProposal("exec_command", tt.args), nil
			}
			return Reply{Text: "done"}, nil
		})}
		a, err := NewAgent(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = a.Run(t.Context(), "test"); !errors.Is(err, tt.want) || runs != tt.runs {
			t.Fatal(tt, err, runs)
		}
		cfg.Runner = p.Runner
		if a, err = NewAgent(cfg); err != nil || len(a.defs) != 0 {
			t.Fatal(a, err)
		}
	}
}
