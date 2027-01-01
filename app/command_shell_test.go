package app

import (
	"bytes"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

type desktopShellRunner struct {
	workspaceTestRunner
	shell string
}

func (r *desktopShellRunner) CommandShell(core.AccessMode) string { return r.shell }

type probedShellRunner struct {
	desktopShellRunner
	pipe, tty bool
}

func (r *probedShellRunner) SandboxShell(shell string, tty bool) bool {
	return shell == r.shell && (tty && r.tty || !tty && r.pipe)
}

func TestScriptJobCapabilities(t *testing.T) {
	r := &probedShellRunner{}
	cfg := workspaceTestConfig(&r.workspaceTestRunner)
	cfg.Runner, cfg.Root = r, t.TempDir()
	e, task := hostToolTask(t, cfg)
	for _, tc := range []struct {
		name      string
		pipe, tty bool
	}{
		{"git-bash", true, false},
		{"pwsh", false, true},
		{"powershell", false, false},
		{"wsl", false, false},
	} {
		r.shell, r.pipe, r.tty = tc.name, tc.pipe, tc.tty
		defs, err := e.Tools().Search(t.Context(), task, "exec_command")
		if err != nil || len(defs) != 1 {
			t.Fatal(err, defs)
		}
		for option, allowed := range map[string]bool{"background": tc.pipe, "tty": tc.tty} {
			script := map[string]any{"command": "echo test", "shell": tc.name, option: true}
			if err := core.ValidateToolArgs(defs[0], raw(script)); (err == nil) != allowed {
				t.Errorf("%s %s allowed=%v, err=%v", tc.name, option, allowed, err)
			}
			script[option] = false
			if err := core.ValidateToolArgs(defs[0], raw(script)); err != nil {
				t.Errorf("foreground %s: %v", tc.name, err)
			}
			if err := core.ValidateToolArgs(defs[0], raw(map[string]any{"argv": []string{"go", "version"}, option: true})); err != nil {
				t.Errorf("argv %s: %v", option, err)
			}
		}
	}
}

func TestDefaultShellBoundBeforeApproval(t *testing.T) {
	for name, shell := range map[string]string{"unspecified": "", "unavailable": "none"} {
		t.Run(name, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			var probes atomic.Int32
			r := &desktopShellRunner{shell: shell}
			r.probe = func(core.ToolContext) { probes.Add(1) }
			cfg := workspaceTestConfig(&r.workspaceTestRunner)
			cfg.Runner, cfg.Root, cfg.Model = r, t.TempDir(), core.ModelFunc(calls.generate)
			e := mustOpen(t, cfg)
			run, first := startAgentRun(t, ctx, e, calls)
			call := resourceCall("exec_command", map[string]any{"command": "go version"})
			if _, err := e.Tools().Call(ctx, run.TaskID, call); !errors.Is(err, core.ErrInvalid) {
				t.Fatal("host inferred an unavailable interpreter", err)
			}
			// A later preference must not rescue a script from an earlier turn.
			r.shell = "pwsh"
			first.answer <- core.Reply{Calls: []core.ProposedCall{{CallID: "script", Tool: call.Tool, Args: call.Args}}}
			next := calls.next(t, ctx, false)
			last := next.req.Messages[len(next.req.Messages)-1]
			if last.Role != "tool" || len(last.Parts) != 1 || !last.Parts[0].Failed || !strings.Contains(last.Text, "invalid_arguments") {
				t.Fatal("model did not receive a correction", last)
			}
			next.answer <- core.Reply{Text: "skipped"}
			if done, err := e.Runs().Wait(ctx, run.ID); err != nil || done.State != "Succeeded" || probes.Load() != 0 || len(r.runs) != 0 {
				t.Fatal(done, err, probes.Load(), r.runs)
			}
		})
	}
	for _, source := range []string{"model", "host"} {
		t.Run(source, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			r := &desktopShellRunner{workspaceTestRunner: workspaceTestRunner{verdict: "ask"}, shell: "git-bash"}
			cfg := workspaceTestConfig(&r.workspaceTestRunner)
			cfg.Runner, cfg.Root, cfg.Model = r, t.TempDir(), core.ModelFunc(calls.generate)
			e := mustOpen(t, cfg)
			run, first := startAgentRun(t, ctx, e, calls)
			const script = `{"command":"echo 'two words'"}`
			const bound = `{"command":"echo 'two words'","shell":"git-bash"}`
			if source == "model" {
				// The user changed preferences while the model was answering.
				r.shell = "pwsh"
				first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("cmd", "exec_command", script)}}
			} else {
				result, err := e.Tools().Call(ctx, run.TaskID, resourceCall("exec_command", map[string]any{"command": "echo 'two words'"}))
				if err != nil || result.State != "Pending" {
					t.Fatal(result, err)
				}
			}
			status, err := waitUntil(ctx, e, func() (Run, bool, error) {
				s, err := e.Runs().Status(ctx, run.ID)
				return s, s.ApprovalID != "" || terminal(s.State), err
			})
			if err != nil || status.ApprovalID == "" || len(r.runs) != 0 {
				t.Fatal(status, err)
			}
			ap, err := e.Approvals().Get(ctx, status.ApprovalID)
			if err != nil || ap.Command != bound {
				t.Fatal("approval must name the original interpreter", ap.Command, err)
			}
			r.shell = "wsl"
			if _, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(ap.Version)); err != nil {
				t.Fatal(err)
			}
			if source == "model" {
				first = calls.next(t, ctx, false)
				messages := first.req.Messages
				if len(messages) < 3 || len(messages[1].Parts) != 1 || messages[1].Parts[0].Text != script {
					t.Fatal("execution binding changed model history", messages)
				}
			}
			first.answer <- core.Reply{Text: "done"}
			if done, err := e.Runs().Wait(ctx, run.ID); err != nil || done.State != "Succeeded" || len(r.runs) != 1 || string(r.runs[0].Call.Args) != bound {
				t.Fatal(done, err, r.runs)
			}
		})
	}
}

func TestWindowsShellModelAndApproval(t *testing.T) {
	ctx := t.Context()
	r := &desktopShellRunner{workspaceTestRunner: workspaceTestRunner{verdict: "ask"}, shell: "git-bash"}
	cfg := workspaceTestConfig(&r.workspaceTestRunner)
	cfg.Runner, cfg.Root = r, t.TempDir()
	e, task := hostToolTask(t, cfg)
	defs, err := e.Tools().Search(ctx, task, "exec_command")
	if err != nil || len(defs) != 1 || !strings.Contains(defs[0].Description, "Git Bash") {
		t.Fatal(defs, err)
	}
	call := resourceCall("exec_command", map[string]any{"shell": "git-bash", "command": "echo hi"})
	calls := []core.ProposedCall{{CallID: "a", Tool: call.Tool, Args: call.Args}}
	r.shell = "pwsh"
	if feedback, err := core.ValidateToolBatch(defs, calls); err != nil || len(feedback) != 0 {
		t.Fatal("in-flight command lost its shell", err)
	}
	next, err := e.Tools().Search(ctx, task, "exec_command")
	if err != nil || len(next) != 1 || !strings.Contains(next[0].Description, "PowerShell 7") {
		t.Fatal("new command did not pick up the updated shell", next, err)
	}
	expectCorrection := func(defs []core.ToolDef) {
		t.Helper()
		feedback, err := core.ValidateToolBatch(defs, calls)
		if err != nil || len(feedback) != 1 || !feedback[0].Failed || feedback[0].CallID != "a" {
			t.Fatal("expected model feedback for unavailable shell", feedback, err)
		}
	}
	expectCorrection(next)
	if err = core.ValidateToolArgs(next[0], raw(map[string]any{"argv": []string{"go", "version"}})); err != nil {
		t.Fatal(err)
	}
	result, err := e.Tools().Call(ctx, task, call)
	if err != nil || result.State != "Pending" {
		t.Fatal(result, err)
	}
	ap, err := e.Approvals().Get(ctx, result.ApprovalID)
	if err != nil || ap.Command != string(call.Args) {
		t.Fatal(ap, err)
	}
	r.shell = "wsl"
	_, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(1))
	if err != nil || len(r.runs) != 1 || !bytes.Equal(r.runs[0].Call.Args, call.Args) {
		t.Fatal("approval switched shell", r.runs, err)
	}
	r.shell = "none"
	missing, err := e.Tools().Search(ctx, task, "exec_command")
	if err != nil || len(missing) != 1 ||
		core.ValidateToolArgs(missing[0], raw(map[string]any{"argv": []string{"go", "version"}})) != nil {
		t.Fatal("missing shell must only allow argv", missing, err)
	}
	expectCorrection(missing)
}
