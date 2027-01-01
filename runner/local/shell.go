package local

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/proc"
)

// Resolve interpreters only within the approved search list. The System32
// bash launcher is WSL, never Git Bash.
func (s searchPath) interpreter(shell string) string {
	system := os.Getenv("SystemRoot")
	switch shell {
	case "powershell", "wsl":
		if !validDirectoryName(system) {
			return ""
		}
		name := filepath.Join(system, "System32", "wsl.exe")
		if shell == "powershell" {
			name = filepath.Join(system, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		}
		if s.executable(name, false) {
			return name
		}
	case "pwsh":
		name, _ := s.resolve("pwsh.exe", "")
		return name
	case "git-bash":
		for _, dir := range s.dirs {
			// A Git installation normally exports Git/cmd, not Git/bin.
			if !s.executable(filepath.Join(dir, "git.exe"), false) && !s.executable(filepath.Join(dir, "git.cmd"), false) && !strings.EqualFold(filepath.Base(filepath.Dir(dir)), "Git") {
				continue
			}
			path := filepath.Join(filepath.Dir(dir), "bin", "bash.exe")
			if s.executable(path, false) {
				return path
			}
		}
	}
	return ""
}

func windowsInterpreter(shell string) string {
	return executableSearch("", EnvironmentConfig{}, nil).interpreter(shell)
}

// WindowsShell resolves a preference to the concrete shell in a tool call.
// Only the initial default may switch from Git Bash to PowerShell. A missing
// explicitly selected interpreter stays selected and fails before launch.
func WindowsShell(preference string) (string, bool) {
	return EnvironmentWindowsShell(preference, EnvironmentConfig{})
}

// EnvironmentWindowsShell previews the preference without running the shell.
func EnvironmentWindowsShell(preference string, cfg EnvironmentConfig) (string, bool) {
	if ValidateEnvironment(cfg) != nil {
		return "", false
	}
	return executableSearch("", cfg, nil).windowsShell(preference)
}

// WindowsShell resolves the active runner's current workspace-specific shell.
func (r *Runner) WindowsShell(preference string) (string, bool) {
	view, err := r.withPreferences(context.Background())
	if err != nil {
		return "", false
	}
	return view.search().windowsShell(preference)
}

func (s searchPath) windowsShell(preference string) (string, bool) {
	switch preference {
	case "", "git-bash":
		if s.interpreter("git-bash") != "" {
			return "git-bash", true
		}
		if preference != "" {
			return "git-bash", false
		}
	case "wsl":
		return "wsl", s.interpreter("wsl") != ""
	case "powershell":
	default:
		return "", false
	}
	if s.interpreter("pwsh") != "" {
		return "pwsh", true
	}
	return "powershell", s.interpreter("powershell") != ""
}

// CommandShell prepares the model's next command definition. Probe a fixed
// script once, outside policy checks, before exposing a restricted shell.
func (r *Runner) CommandShell(mode core.AccessMode) string {
	if runtime.GOOS != "windows" {
		return "sh" // Same interpreter as the workspace terminal.
	}
	if r.cfg.WindowsShell == nil {
		return "" // Non-desktop hosts select their own interpreter explicitly.
	}
	view, err := r.withPreferences(context.Background())
	if err != nil {
		return "none"
	}
	shell, available := view.search().windowsShell(view.cfg.WindowsShell())
	if !available {
		return "none"
	}
	if mode == core.WorkspaceWrite || r.cfg.Sandbox || r.WorktreesEnabled() {
		if !view.sandboxShell(shell, false) && (r.cfg.Sandbox || r.WorktreesEnabled()) {
			return "none"
		}
	}
	return shell
}

type shellProbe struct {
	shell string
	tty   bool
}

type shellCapability struct {
	ready     chan struct{}
	available bool
}

// SandboxShell tests only a trusted interpreter with fixed input in an
// empty private directory. Never probe the user's script or run a fallback.
func (r *Runner) SandboxShell(shell string, tty bool) bool {
	view, err := r.withPreferences(context.Background())
	if err != nil {
		return false
	}
	return view.sandboxShell(shell, tty)
}

func (r *Runner) sandboxShell(shell string, tty bool) bool {
	if runtime.GOOS != "windows" || shell == "wsl" {
		return false
	}
	search := r.search()
	path := search.interpreter(shell)
	if path == "" {
		return false
	}
	env := search.environment(r.cfg.Environment)
	key := shellProbe{shell, tty}
	grants := r.shellGrants(path)
	cacheKey := key.cacheKey(path, env, grants...)
	result := &shellCapability{ready: make(chan struct{})}
	if cached, loaded := r.shellProbes.LoadOrStore(cacheKey, result); loaded {
		result = cached.(*shellCapability)
		<-result.ready
	} else {
		result.available = key.run(search, env, grants)
		close(result.ready)
	}
	return result.available
}

// A shell selected after a settings or PATH change needs its own probe.
func (r *Runner) shellGrants(path string) []proc.DirectoryAccess {
	// A probe may read its own approved installation, never the workspace
	// or any unrelated development directory. It never needs write access.
	for _, g := range r.sandboxDirectories() {
		if checkpointInside(g.Path, path) {
			g.Write = false
			return []proc.DirectoryAccess{g}
		}
	}
	return nil
}

func (p shellProbe) cacheKey(path string, env []string, grants ...proc.DirectoryAccess) string {
	return stateKey(p.shell, p.tty, path, env, grants)
}

func (p shellProbe) run(search searchPath, env []string, grants []proc.DirectoryAccess) bool {
	dir, err := os.MkdirTemp("", "quail-shell-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	// Both Bash and PowerShell support this literal command.
	in := command{Shell: p.shell, TTY: p.tty, Command: "echo quail-shell-ready; exit 42"}
	args, err := in.argumentsFor(search, dir)
	if err != nil {
		return false
	}
	var out bytes.Buffer
	child, err := proc.Start(proc.Spec{Argv: args, Dir: dir, Root: dir, Env: env, Trusted: grants, Stdout: &out,
		TTY: p.tty || p.shell == "powershell", Sandbox: true, WindowsSandboxEnv: func(tmp string) []string { return jobEnvironment(env, tmp) }})
	if err != nil {
		return false
	}
	timer := time.AfterFunc(5*time.Second, func() { _ = child.Stop() })
	defer timer.Stop()
	code, err := child.Wait()
	return err == nil && code == 42 && strings.Contains(out.String(), "quail-shell-ready")
}

// The model or terminal has already primed this result. Preflight and
// dispatch must not spawn probes themselves or re-read the live preference.
func (r *Runner) needsHostShell(in command) bool {
	if in.usesWSL() {
		return true
	}
	if runtime.GOOS != "windows" || r.cfg.WindowsShell == nil || len(in.Argv) > 0 {
		return false
	}
	shell := in.Shell
	if shell == "bash" {
		shell = "git-bash"
	}
	switch shell {
	case "git-bash", "pwsh", "powershell":
		// A reopened runner has no probe for an older pending proposal.
		// Never assume an untested pipe or TTY is usable.
		search := r.search()
		path := search.interpreter(shell)
		key := shellProbe{shell, in.TTY}.cacheKey(path, search.environment(r.cfg.Environment), r.shellGrants(path)...)
		if cached, ok := r.shellProbes.Load(key); ok {
			result := cached.(*shellCapability)
			select {
			case <-result.ready:
				return !result.available
			default:
			}
		}
		return true
	}
	return false
}

func (in command) arguments(dir string) ([]string, error) {
	return in.argumentsFor(executableSearch("", EnvironmentConfig{}, nil), dir)
}

func (in command) argumentsFor(search searchPath, dir string) ([]string, error) {
	name := in.Shell
	if name == "" || name == "none" {
		if len(in.Argv) == 0 || strings.TrimSpace(in.Argv[0]) == "" {
			return nil, core.ErrInvalid
		}
		return in.Argv, nil
	}
	if runtime.GOOS == "windows" && name != "sh" {
		if name == "bash" {
			name = "git-bash"
		}
		name = search.interpreter(name)
		if name == "" {
			return nil, ErrShellNotFound
		}
	} else if in.Shell == "git-bash" || in.Shell == "wsl" {
		return nil, core.ErrUnsupported
	}
	switch in.Shell {
	case "sh", "bash", "git-bash":
		return []string{name, "-c", in.Command}, nil
	case "wsl":
		// Keep the script an opaque argument. --cd fails if the Windows
		// workspace cannot be mapped into the default distribution.
		return []string{name, "--cd", dir, "--exec", "/bin/bash", "-c", in.Command}, nil
	case "powershell", "pwsh":
		args := []string{name, "-NoLogo", "-NoProfile"}
		if !in.TTY {
			args = append(args, "-NonInteractive")
		}
		return append(args, "-Command", in.Command), nil
	}
	return nil, core.ErrInvalid
}

// WSL is launched by a service outside the Windows Job Object. The Windows
// restricted token cannot be relied on to constrain the Linux workload.
func (in command) usesWSL() bool {
	if in.Shell == "wsl" {
		return true
	}
	if runtime.GOOS != "windows" || len(in.Argv) == 0 {
		return false
	}
	path := strings.ToLower(filepath.Clean(in.Argv[0]))
	switch strings.TrimSuffix(filepath.Base(path), ".exe") {
	case "wsl":
		return true
	case "bash":
		return path == filepath.Base(path) || strings.EqualFold(filepath.Dir(path), filepath.Join(os.Getenv("SystemRoot"), "System32"))
	}
	return false
}
