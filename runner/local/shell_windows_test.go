package local

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestWindowsShellResolution(t *testing.T) {
	root := filepath.Join(t.TempDir(), "测试 work")
	pf, win := filepath.Join(root, "Program Files"), filepath.Join(root, "Windows")
	t.Setenv("ProgramFiles", pf)
	t.Setenv("SystemRoot", win)
	install := func(base, rel string) string {
		t.Helper()
		path := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	check := func(pref, want string, ok bool) {
		t.Helper()
		if shell, found := WindowsShell(pref); shell != want || ok != found {
			t.Fatalf("preference %q resolved to %q / %v", pref, shell, found)
		}
	}
	install(win, "System32/bash.exe")
	wsl := install(win, "System32/wsl.exe")
	check("git-bash", "git-bash", false)
	check("wsl", "wsl", true)
	check("", "powershell", false)
	install(win, "System32/WindowsPowerShell/v1.0/powershell.exe")
	check("", "powershell", true)
	install(pf, "PowerShell/7/pwsh.exe")
	check("", "pwsh", true)
	git := install(pf, "Git/bin/bash.exe")
	check("", "git-bash", true)
	check("powershell", "pwsh", true)
	check("wsl", "wsl", true)
	const script = "echo 'a b' && printf 测试"
	for shell, want := range map[string][]string{
		"git-bash": {git, "-c", script},
		"bash":     {git, "-c", script},
		"wsl":      {wsl, "--cd", root, "--exec", "/bin/bash", "-c", script},
	} {
		args, err := (command{Shell: shell, Command: script}).arguments(root)
		if err != nil || !slices.Equal(args, want) {
			t.Fatalf("%q: %q / %v", shell, args, err)
		}
	}
}

func TestWindowsShellWorkspace(t *testing.T) {
	r, tc := fixture(t)
	tc.Mode = core.WorkspaceWrite
	for _, args := range []map[string]any{{"shell": "wsl", "command": "pwd"}, {"argv": []string{"wsl.exe", "pwd"}}} {
		checkWorkspace(t, r, tool(tc, "exec_command", args), "ask")
		args["tty"] = true
		checkWorkspace(t, r, tool(tc, "exec_command", args), "deny")
	}
	r.cfg.Sandbox = true
	checkWorkspace(t, r, tool(tc, "exec_command", map[string]any{"shell": "wsl", "command": "pwd"}), "deny")
}

func TestWindowsShellScript(t *testing.T) {
	for shell, script := range map[string]string{
		"git-bash":   "printf shell-ok; exit 42",
		"powershell": "Write-Output shell-ok; exit 42",
		"pwsh":       "Write-Output shell-ok; exit 42",
	} {
		t.Run(shell, func(t *testing.T) {
			if windowsInterpreter(shell) == "" {
				t.Skip("interpreter not installed")
			}
			r, tc := fixture(t)
			r.cfg.WindowsShell = func() string { return "" }
			tc.Mode = core.FullAccess
			call := tool(tc, "exec_command", map[string]any{"shell": shell, "command": script})
			v := run(t, r, call)
			if v.Code != 42 || !strings.Contains(v.Output, "shell-ok") || v.ID != "" {
				t.Fatalf("script did not run in the foreground: %+v", v)
			}
		})
	}
}

func TestWindowsShellSandboxProbe(t *testing.T) {
	for _, shell := range []string{"git-bash", "pwsh", "powershell"} {
		t.Run(shell, func(t *testing.T) {
			if windowsInterpreter(shell) == "" {
				t.Skip("interpreter not installed")
			}
			r, tc := fixture(t)
			r.cfg.WindowsShell = func() string { return "" }
			tc.Mode = core.WorkspaceWrite
			for _, tty := range []bool{false, true} {
				want := "allow"
				if !r.SandboxShell(shell, tty) {
					want = "ask"
					if tty {
						want = "deny"
					}
				}
				call := tool(tc, "exec_command", map[string]any{"shell": shell, "command": "echo hello", "tty": tty})
				checkWorkspace(t, r, call, want)
				t.Logf("tty=%v: %s", tty, want)
			}
		})
	}
}

func TestWindowsShellUnknownSandboxMode(t *testing.T) {
	r, tc := fixture(t)
	r.cfg.WindowsShell = func() string { return "git-bash" }
	tc.Mode = core.WorkspaceWrite
	command := map[string]any{"shell": "git-bash", "command": "echo ok"}
	checkWorkspace(t, r, tool(tc, "exec_command", command), "ask")
	command["tty"] = true
	checkWorkspace(t, r, tool(tc, "exec_command", command), "deny")
	// An active probe of the same shell must not block preflight or opt it in.
	result := &shellCapability{ready: make(chan struct{})}
	search := r.search()
	r.shellProbes.Store(shellProbe{"git-bash", true}.cacheKey(search.interpreter("git-bash"), search.environment(r.cfg.Environment)), result)
	checkWorkspace(t, r, tool(tc, "exec_command", command), "deny")
	result.available = true
	close(result.ready)
	checkWorkspace(t, r, tool(tc, "exec_command", command), "allow")
	command["tty"] = false
	checkWorkspace(t, r, tool(tc, "exec_command", command), "ask")
	checkWorkspace(t, r, tool(tc, "exec_command", map[string]any{"argv": []string{"go", "version"}, "tty": true}), "allow")
}
