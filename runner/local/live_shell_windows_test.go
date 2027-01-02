//go:build windows && live

package local

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

// Opt in only on a machine with a configured default distribution. The shell
// runs a fixed script in an isolated, empty test directory, never user code.
func TestLiveWindowsWSL(t *testing.T) {
	if os.Getenv("QUAIL_LIVE_WSL") != "1" {
		t.Skip("requires an installed WSL distribution")
	}
	r, tc := fixture(t)
	r.cfg.WindowsShell = func() string { return "wsl" }
	tc.Mode = core.FullAccess
	const sub = "路径 space"
	if err := os.Mkdir(filepath.Join(tc.Root, sub), 0700); err != nil {
		t.Fatal(err)
	}
	v := run(t, r, tool(tc, "exec_command", map[string]any{
		"command": `printf '%s\n' "${PWD##*/}"; printf 'from-wsl' > marker; exit 42`,
		"shell":   "wsl", "cwd": sub, "timeout_ms": 30000, "wait_ms": 30000,
	}))
	if v.Code != 42 || !strings.Contains(v.Output, sub) || v.ID != "" {
		t.Fatalf("WSL command did not preserve directory and exit status: %+v", v)
	}
	body, err := os.ReadFile(filepath.Join(tc.Root, sub, "marker"))
	if err != nil || string(body) != "from-wsl" {
		t.Fatal("unexpected workspace mapping", err)
	}
}

// Confirm the Linux command side of a stop, not just the Windows launcher.
// The child exits within two seconds even if the stop fails.
func TestLiveWindowsWSLStop(t *testing.T) {
	if os.Getenv("QUAIL_LIVE_WSL") != "1" {
		t.Skip("requires an installed WSL distribution")
	}
	r, tc := fixture(t)
	r.cfg.WindowsShell = func() string { return "wsl" }
	child := run(t, r, tool(tc, "exec_command", map[string]any{
		"command": `(printf ready > ready; sleep 2; printf late > late) & wait`,
		"shell":   "wsl", "background": true, "timeout_ms": 20000,
	}))
	deadline := time.Now().Add(12 * time.Second)
	for {
		if b, err := os.ReadFile(filepath.Join(tc.Root, "ready")); err == nil && string(b) == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("could not observe the Linux child")
		}
		time.Sleep(20 * time.Millisecond)
	}
	run(t, r, child.control(tc, "job_stop"))
	v := child.wait(t, r)
	time.Sleep(2400 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(tc.Root, "late")); !os.IsNotExist(err) {
		t.Fatalf("Linux child survived stopping the WSL launcher (reported %s)", v.State)
	}
	if v.State != "Stopped" {
		t.Fatal(v.State)
	}
}
