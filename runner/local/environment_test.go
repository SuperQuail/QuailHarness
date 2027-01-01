package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestGoEnvironment(t *testing.T) {
	path, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	r, err := New(Config{Root: root, TrustedPath: []string{filepath.Dir(path)}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = os.WriteFile(filepath.Join(root, "simple_test.go"), []byte(`package simple
import "testing"
func TestOK(t *testing.T) {}`), 0600); err != nil {
		t.Fatal(err)
	}
	tc := core.ToolContext{Root: root, Mode: core.FullAccess}
	v := run(t, r, tool(tc, "exec_command", map[string]any{"argv": []string{"go", "test", "simple_test.go"}, "timeout_ms": 180000}))
	if v.Code != 0 || v.State != "Exited" || !strings.Contains(v.Output, "ok") {
		t.Fatal(v)
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
}

func TestRestrictedPowerShell(t *testing.T) {
	if os.Getenv("OS") != "Windows_NT" {
		t.Skip("Windows PowerShell only")
	}
	r, tc := fixture(t)
	tc.Mode = core.AutoApprove
	call := tool(tc, "exec_command", map[string]any{"shell": "powershell", "command": "Write-Output shell-ok; exit 42"})
	if v := run(t, r, call); v.Code != 42 || !strings.Contains(v.Output, "shell-ok") {
		t.Fatalf("reviewed PowerShell command failed: %+v", v)
	}
	r.cfg.Sandbox = true
	_, err := r.Run(t.Context(), call)
	if !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("detached Windows PowerShell must fail closed: %v", err)
	}
}

func TestInputDoesNotBlockStop(t *testing.T) {
	r, tc := fixture(t)
	v := run(t, r, child(t, tc, "sleep", map[string]any{"tty": true}))
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := r.Run(ctx, tool(tc, "job_input", map[string]any{"job_id": v.ID, "process_ref": v.Ref, "chars": strings.Repeat("x", 1<<20)}))
	if err != nil && !errors.Is(err, core.ErrOutcomeUnknown) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("blocked input")
	}
	run(t, r, v.control(tc, "job_stop"))
	if v.wait(t, r).State != "Stopped" {
		t.Fatal(v)
	}
}
