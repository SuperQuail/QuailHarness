package local

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func shellArgs(script string) []string {
	if runtime.GOOS == "windows" {
		return []string{filepath.ToSlash(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")), "/d", "/c", script}
	}
	return []string{"/bin/sh", "-c", script}
}

func checkWorkspace(t *testing.T, r *Runner, tc core.ToolContext, want string) {
	t.Helper()
	d, err := r.CheckWorkspaceCommand(t.Context(), tc)
	if err != nil || d.Verdict != want {
		t.Fatalf("%s: %+v %v, want %s", tc.Call.Args, d, err, want)
	}
	if want == "ask" && (!strings.Contains(d.Reason, "once") || !strings.Contains(d.Reason, "host permissions") || strings.Contains(d.Reason, "UNTRUSTED")) {
		t.Fatal(d)
	}
}

func TestWorkspaceTargets(t *testing.T) {
	r, tc := fixture(t)
	tc.Mode = core.WorkspaceWrite
	outside := filepath.Join(t.TempDir(), "UNTRUSTED file.txt")
	if err := os.Mkdir(filepath.Join(tc.Root, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"go", "test", "./..."}, {"/bin/sh", "-c", "go test ./... >/dev/null 2>&1"}, {"cmd", "/c", "echo hi >NUL"}, {"write", filepath.Join(tc.Root, "new")}, {"cmd.exe", "/d", "/c", "(echo text)>out.txt && type out.txt"}, {"/bin/sh", "-c", "/bin/echo text >out.txt"}, {"go", "build", "--output=sub/../file"}} {
		checkWorkspace(t, r, tool(tc, "exec_command", map[string]any{"argv": args}), "allow")
	}
	for _, args := range [][]string{{"write", "../file"}, {"copy", "a", `..\file`}, {"write", outside}, {"go", "build", "--output=" + outside}, shellArgs("echo test>>../outside.txt"), shellArgs(`echo text>"` + outside + `"`), {"pwsh", "-Command", `Set-Content -Path '../file' -Value text`}} {
		call := tool(tc, "exec_command", map[string]any{"argv": args})
		checkWorkspace(t, r, call, "ask")
		if _, err := r.Run(t.Context(), call); !errors.Is(err, core.ErrDenied) {
			t.Fatal(args, err)
		}
	}
	checkWorkspace(t, r, tool(tc, "exec_command", map[string]any{"shell": "sh", "command": "cp a ../file", "cwd": "sub"}), "allow")
	checkWorkspace(t, r, tool(tc, "exec_command", map[string]any{"shell": "sh", "command": "cp a ../file"}), "ask")
	checkWorkspace(t, r, tool(tc, "exec_command", map[string]any{"argv": []string{"write", "../file"}, "cwd": ".."}), "deny")
	if files, err := os.ReadDir(tc.Root); err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(tc.Root, "link")); err == nil {
		checkWorkspace(t, r, tool(tc, "exec_command", map[string]any{"argv": []string{"touch", "link/new"}}), "ask")
	}
}

func TestWorkspaceApproval(t *testing.T) {
	r, tc := fixture(t)
	tc.Mode = core.WorkspaceWrite
	call := child(t, tc, "slow", map[string]any{"sandbox_permissions": "require_escalated", "justification": "UNTRUSTED", "wait_ms": 0})
	checkWorkspace(t, r, call, "ask")
	deny := func(c core.ToolContext) {
		t.Helper()
		if _, err := r.Run(t.Context(), c); !errors.Is(err, core.ErrDenied) {
			t.Fatal(c.Mode, err)
		}
	}
	deny(call)
	for _, mode := range []core.AccessMode{core.AutoApprove, core.FullAccess, core.ReadOnly} {
		other := call
		other.Mode = mode
		deny(other)
		other.WorkspaceEscalated = true
		deny(other)
	}
	call.WorkspaceEscalated = true
	deny(call)
	call.CallID = "call"
	deny(call)
	call.ActionID = "once"
	a, err := r.Run(t.Context(), call)
	v := parse(t, a, err)
	if v.ID != "" || v.Output != "startfinish" || !bytes.Contains(a, []byte(`"sandboxed":false`)) {
		t.Fatal(string(a))
	}
	b, err := r.Run(t.Context(), call)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatal(string(b), err)
	}
	call.WorkspaceEscalated = false
	if _, err = r.Run(t.Context(), call); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	call.WorkspaceEscalated = true
	call.ActionID = "ordinary"
	deny(child(t, call, "cwd", nil))
	for _, flag := range []string{"background", "tty"} {
		call.ActionID = flag
		c := tool(call, "exec_command", map[string]any{"argv": shellArgs("echo hi >../outside"), flag: true})
		checkWorkspace(t, r, c, "deny")
		deny(c)
	}
	call.ActionID = "forced"
	r.cfg.Sandbox = true
	checkWorkspace(t, r, call, "deny")
	deny(call)
}

func TestWorkspaceSystemSandbox(t *testing.T) {
	r, tc := fixture(t)
	tc.Mode = core.WorkspaceWrite
	script := "(echo text)>out.txt && cat out.txt"
	if runtime.GOOS == "windows" {
		script = "(echo text)>out.txt && type out.txt"
	}
	call := tool(tc, "exec_command", map[string]any{"argv": shellArgs(script)})
	checkWorkspace(t, r, call, "allow")
	data, err := r.Run(t.Context(), call)
	if runtime.GOOS == "linux" && err != nil && strings.Contains(err.Error(), "sandbox unavailable") && strings.Contains(err.Error(), "require_escalated") {
		if _, statErr := os.Stat(filepath.Join(tc.Root, "out.txt")); !os.IsNotExist(statErr) {
			t.Fatal(statErr)
		}
		t.Logf("verified fail-closed launch: %v", err)
		return
	}
	v := parse(t, data, err)
	content, err := os.ReadFile(filepath.Join(tc.Root, "out.txt"))
	if err != nil || strings.TrimSpace(string(content)) != "text" || strings.TrimSpace(v.Output) != "text" || v.Code != 0 || !bytes.Contains(data, []byte(`"sandboxed":true`)) {
		t.Fatal(string(data), err)
	}
	t.Logf("%s => %s", call.Call.Args, data)
	auto := tool(tc, "exec_command", map[string]any{"argv": shellArgs("echo auto")})
	auto.Mode = core.AutoApprove
	d, err := core.AuthorizeTool(t.Context(), auto, r, nil)
	if err != nil || d.Verdict != core.VerdictReview {
		t.Fatal(d, err)
	}
	for _, forced := range []bool{false, true} {
		r.cfg.Sandbox = forced
		autoData, err := r.Run(t.Context(), auto)
		var receipt struct {
			Sandboxed *bool `json:"sandboxed"`
			ExitCode  *int  `json:"exit_code"`
		}
		if err != nil || json.Unmarshal(autoData, &receipt) != nil || receipt.Sandboxed == nil || *receipt.Sandboxed != forced || receipt.ExitCode == nil || *receipt.ExitCode != 0 {
			t.Fatalf("forced=%t: %s, %v", forced, autoData, err)
		}
	}
	r.cfg.Sandbox = false
	// A path computed inside a script must remain restricted. The marker
	// detects both a second sandbox attempt and a fallback to the host.
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "blocked.txt")
	rel, err := filepath.Rel(tc.Root, outside)
	if err != nil {
		t.Fatal(err)
	}
	script = `echo attempt >> attempts; echo fail > "$PWD/` + rel + `"`
	if runtime.GOOS == "windows" {
		script = `(echo attempt)>>attempts & (echo fail)>%CD%\` + rel
	}
	args := shellArgs(script)
	data, err = r.Run(t.Context(), tool(tc, "exec_command", map[string]any{"argv": args}))
	v = parse(t, data, err)
	attempts, err := os.ReadFile(filepath.Join(tc.Root, "attempts"))
	if err != nil || strings.TrimSpace(string(attempts)) != "attempt" || v.Code == 0 || !bytes.Contains(data, []byte("require_escalated")) {
		t.Fatal(string(data), string(attempts), err)
	}
	if _, err = os.Stat(outside); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestWorkspaceOneExternalWrite(t *testing.T) {
	r, tc := fixture(t)
	tc.Mode = core.WorkspaceWrite
	target := filepath.Join(t.TempDir(), "approved.txt")
	rel, err := filepath.Rel(tc.Root, target)
	if err != nil {
		t.Fatal(err)
	}
	call := tool(tc, "exec_command", map[string]any{"argv": shellArgs("(echo approved)>>" + rel), "wait_ms": 0})
	checkWorkspace(t, r, call, "ask")
	if _, err := r.Run(t.Context(), call); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	call.ActionID = "external"
	call.CallID = "call"
	call.WorkspaceEscalated = true
	for range 2 {
		v := run(t, r, call)
		if v.ID != "" || v.State != "Exited" || v.Code != 0 {
			t.Fatal(v)
		}
	}
	data, err := os.ReadFile(target)
	if err != nil || strings.TrimSpace(string(data)) != "approved" {
		t.Fatal(string(data), err)
	}
}

func TestWorkspaceInputOrigin(t *testing.T) {
	r, tc := fixture(t)
	tc.Mode = core.WorkspaceWrite
	for _, mode := range []core.AccessMode{core.FullAccess, core.AutoApprove, core.WorkspaceWrite} {
		j := &job{id: "job", ref: "ref", mode: mode, scope: tc.Scope, tty: true, sandbox: true, background: true, state: "Running", done: make(chan struct{})}
		r.jobs[j.id] = j
		c := tool(tc, "job_input", map[string]any{"job_id": j.id, "chars": "x"})
		if mode == core.WorkspaceWrite {
			checkWorkspace(t, r, c, "allow")
			j.sandbox = false
		}
		checkWorkspace(t, r, c, "deny")
		c.Call.Args = json.RawMessage(`{"job_id":"job","chars":"x","process_ref":"ref"}`)
		if _, err := r.Run(t.Context(), c); !errors.Is(err, core.ErrDenied) {
			t.Fatal(mode, err)
		}
		delete(r.jobs, j.id)
	}
}
