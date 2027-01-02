//go:build (linux && !android) || (darwin && !ios)

package proc

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func startUnix(t *testing.T, s Spec) Process {
	t.Helper()
	p, err := Start(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Stop(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func waitUnix(t *testing.T, p Process, want int) {
	t.Helper()
	timer := time.AfterFunc(8*time.Second, func() { p.Stop() })
	defer timer.Stop()
	if code, err := p.Wait(); err != nil || code != want {
		t.Fatalf("Wait = (%d, %v), want (%d, nil)", code, err, want)
	}
}

func TestUnixPipes(t *testing.T) {
	var out, stderr bytes.Buffer
	s := Spec{Argv: []string{"/bin/sh", "-c", `printf '%s' "$1"; printf problem >&2; exit 27`, "sh", "a b; $HOME"}, Stdout: &out, Stderr: &stderr}
	waitUnix(t, startUnix(t, s), 27)
	if out.String() != s.Argv[4] || stderr.String() != "problem" {
		t.Fatalf("stdout %q stderr %q", out.String(), stderr.String())
	}
	out.Reset()
	payload := strings.Repeat("x", 64000)
	waitUnix(t, startUnix(t, Spec{Argv: []string{"/usr/bin/printf", "%s%s", payload, payload}, Stdout: &out}), 0)
	if out.String() != payload+payload {
		t.Fatalf("drained %d bytes", out.Len())
	}
}

func TestUnixPTY(t *testing.T) {
	var out bytes.Buffer
	p := startUnix(t, Spec{TTY: true, Stdout: &out, Argv: []string{"/bin/sh", "-c", `test -t 0 && test -t 1 && test -t 2 || exit 2; read -r v </dev/tty; printf 'reply=%s\n' "$v" >&2`}})
	if _, err := p.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	waitUnix(t, p, 0)
	if !strings.Contains(out.String(), "reply=hello") {
		t.Fatalf("PTY output %q", out.String())
	}
	if _, err := p.Write([]byte("x")); err == nil {
		t.Fatal("write to closed PTY succeeded")
	}
}

type pidWriter struct {
	bytes.Buffer
	ready chan string
}

func (w *pidWriter) Write(b []byte) (int, error) {
	n, err := w.Buffer.Write(b)
	if line, _, ok := strings.Cut(w.String(), "\n"); ok {
		select {
		case w.ready <- strings.TrimSpace(line):
		default:
		}
	}
	return n, err
}

func TestUnixStopGroup(t *testing.T) {
	// Reap the child on TERM, then force escalation for the leader.
	w := &pidWriter{ready: make(chan string, 1)}
	p := startUnix(t, Spec{TTY: true, Stdout: w, Argv: []string{"/bin/sh", "-c", `trap 'wait "$child"; trap "" TERM; while :; do :; done' TERM; sleep 30 & child=$!; echo "$child"; wait "$child"; while :; do :; done`}})
	var pid int
	select {
	case line := <-w.ready:
		var err error
		pid, err = strconv.Atoi(line)
		if err != nil || pid <= 1 {
			t.Fatalf("bad child pid %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not start")
	}
	stopped := make(chan error, 2)
	written := make(chan struct{})
	go func() { defer close(written); p.Write(bytes.Repeat([]byte("x"), 256*1024)) }()
	for range 2 {
		go func() { stopped <- p.Stop() }()
	}
	waitUnix(t, p, 137)
	for range 2 {
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-written:
	case <-time.After(time.Second):
		t.Fatal("blocked PTY write")
	}
	if err := unix.Kill(pid, 0); err != unix.ESRCH {
		t.Fatalf("child %d still exists: %v", pid, err)
	}
}

func TestUnixSandboxUnavailable(t *testing.T) {
	root := t.TempDir()
	s := Spec{Root: root, Sandbox: true, Argv: []string{"/bin/sh", "-c", "exit 0"}}
	missing := filepath.Join(root, "missing-helper")
	_, err := sandbox(s, func(string, string) []string { return []string{missing} })
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing sandbox helper: %v", err)
	}
}

func TestUnixSandbox(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, `workspace "quoted"`)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside")
	inside := filepath.Join(root, "inside")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	s := Spec{Sandbox: true, Root: root, Dir: root, Argv: []string{"/bin/sh", "-c", `echo ok > inside || exit 2; echo bad > link; echo bad > "$1"; exit 0`, "sh", outside}}
	invalid := s
	invalid.Root = "/"
	if p, err := Start(invalid); err == nil {
		p.Stop()
		t.Fatal("unsafe sandbox accepted")
	}
	p, err := Start(s)
	if err != nil {
		if _, statErr := os.Stat(inside); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("fallback executed: %v", statErr)
		}
		probe := exec.CommandContext(t.Context(), "/usr/bin/bwrap", "--unshare-user", "--unshare-pid", "--ro-bind", "/", "/", "--", "/usr/bin/true")
		if runtime.GOOS == "darwin" {
			probe = exec.CommandContext(t.Context(), "/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)(deny file-write*)", "/usr/bin/true")
		}
		if probe.Run() == nil {
			t.Fatalf("sandbox available but launch rejected: %v", err)
		}
		t.Skipf("sandbox unavailable, launch refused: %v", err)
	}
	waitUnix(t, p, 0)
	if b, err := os.ReadFile(inside); err != nil || string(b) != "ok\n" {
		t.Fatalf("workspace write %q: %v", b, err)
	}
	if _, err := os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sandbox allowed outside write: %v", err)
	}
}
