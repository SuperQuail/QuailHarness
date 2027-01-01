package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestWindowsBatchLaunch(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(t.TempDir(), "tool dir")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"npm.cmd", "npx.bat"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("@echo off\r\necho %~1,%~2,%~3\r\nexit /b 42\r\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := EnvironmentConfig{ExtraPath: []string{bin}}
	info, err := InspectEnvironment(root, cfg)
	if err != nil || info.Tools[2].Path != filepath.Join(bin, "npm.cmd") {
		t.Fatal(info, err)
	}
	r, err := New(Config{Root: root, Environment: cfg})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	tc := core.ToolContext{Root: root, Mode: core.AutoApprove}
	for _, name := range []string{"npm", "npm.cmd", "npx", filepath.Join(bin, "npx.bat")} {
		v := run(t, r, tool(tc, "exec_command", map[string]any{"argv": []string{name, "run", "test:ui", "a b"}}))
		if v.Code != 42 || strings.TrimSpace(v.Output) != "run,test:ui,a b" {
			t.Fatalf("argv for %s: %+v", name, v)
		}
	}
	for _, bad := range []string{"x&echo bad", "a | b", "%CD%", "a!", "foo>file", "a\r\nb", "a\"b", "^", "x(y)"} {
		if _, err := r.Run(t.Context(), tool(tc, "exec_command", map[string]any{"argv": []string{"npm", bad}})); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("accepted %q: %v", bad, err)
		}
	}
}

func TestWindowsEnvironmentShell(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	fake := filepath.Join(bin, "pwsh.exe")
	if err := os.WriteFile(fake, []byte("unlaunchable"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := EnvironmentConfig{ExtraPath: []string{bin}}
	search := executableSearch(root, cfg, nil)
	if got := search.interpreter("pwsh"); got != fake {
		t.Fatal(got)
	}
	if shell, ok := EnvironmentWindowsShell("powershell", cfg); shell != "pwsh" || !ok {
		t.Fatal(shell, ok)
	}
	r, err := New(Config{Root: root, Environment: cfg})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	tc := core.ToolContext{Root: root, Mode: core.AutoApprove}
	_, err = r.Run(t.Context(), tool(tc, "exec_command", map[string]any{"shell": "pwsh", "command": "echo hi"}))
	if !errors.Is(err, ErrProcessStart) {
		t.Fatal(err)
	}
	if _, err := (command{Shell: "pwsh", Command: "echo hi"}).argumentsFor(searchPath{}, root); !errors.Is(err, ErrShellNotFound) || !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestWindowsTemporaryDirectory(t *testing.T) {
	root := t.TempDir()
	r, err := New(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	tc := core.ToolContext{Root: root, Mode: core.WorkspaceWrite}
	v := run(t, r, tool(tc, "exec_command", map[string]any{"argv": []string{"cmd.exe", "/d", "/c", "echo %TEMP%#%TMP%"}}))
	parts := strings.Split(strings.TrimSpace(v.Output), "#")
	if v.Code != 0 || len(parts) != 2 || !strings.HasPrefix(filepath.Base(parts[0]), "quail-sandbox-") || parts[0] != parts[1] {
		t.Fatalf("sandbox temp mismatch: %+v", v)
	}
	if _, err = os.Stat(parts[0]); !os.IsNotExist(err) {
		t.Fatal("temporary cache not cleaned up")
	}
}
