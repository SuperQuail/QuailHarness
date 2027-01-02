package ssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestUserService(t *testing.T) {
	testUserService(t, t.TempDir())
}

func TestUserServiceLongHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), strings.Repeat("h", 120))
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	testUserService(t, home)
}

func testUserService(t *testing.T, home string) {
	t.Setenv("HOME", home)
	a := t.TempDir()
	b := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	socket := filepath.Join(home, ".qh-runner", "control.sock")
	start := func() func() {
		lifetime, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- Serve(lifetime, a, b) }()
		for {
			if _, err := os.Stat(socket); err == nil {
				break
			}
			select {
			case err := <-done:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
		return func() {
			stop()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(socket); !os.IsNotExist(err) {
				t.Fatalf("expected socket removal, Lstat returned %v", err)
			}
		}
	}
	open := func() (io.ReadWriteCloser, error) {
		client, remote := net.Pipe()
		go func() { defer remote.Close(); _ = Bridge(remote, remote) }()
		return client, nil
	}
	stop := start()
	cfg := Config{Host: "test", Root: a}
	c, err := dial(ctx, cfg, open)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	other, err := dial(ctx, Config{Host: "test", Root: b}, open)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if c.Identity() == other.Identity() || c.Generation() != other.Generation() {
		t.Fatal("workspace identity")
	}
	if _, err = dial(ctx, Config{Host: "test", Root: t.TempDir()}, open); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	f := fixture{c: c, root: a}
	tc := f.tool("write_file", "once", map[string]string{"path": "note", "content": "hello", "expected_version": "absent"})
	if _, err = c.Run(ctx, tc); err != nil {
		t.Fatal(err)
	}
	stop()
	stop = start()
	defer stop()
	if err = c.Reconnect(ctx); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	cfg.Identity = c.Identity()
	fresh, err := dial(ctx, cfg, open)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if result, e := fresh.Reconcile(ctx, "once"); e != nil || result.State != "Succeeded" {
		t.Fatal(result, e)
	}
	if err = os.Rename(a, a+".old"); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(a+".old", a)
	if err = os.Mkdir(a, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(a)
	if err = fresh.ValidateWorkspace(ctx, core.WorkspaceRef{}); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
}
func TestCommonDir(t *testing.T) {
	root := t.TempDir()
	worktree := t.TempDir()
	common := filepath.Join(root, ".git")
	admin := filepath.Join(common, "worktrees", "w")
	for _, dir := range []string{admin, filepath.Join(common, "objects")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{filepath.Join(common, "HEAD"): "ref: refs/heads/main\n", filepath.Join(admin, "HEAD"): "ref: refs/heads/feature\n", filepath.Join(admin, "commondir"): "../..\n", filepath.Join(worktree, ".git"): "gitdir: " + admin + "\n"} {
		if err := os.WriteFile(name, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if repository(root) == "" || repository(root) != repository(worktree) || repository(t.TempDir()) != "" {
		t.Fatal("shared Git metadata")
	}
}
func TestPTYReconnect(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	launch := f.tool("exec_command", "pty", map[string]any{"argv": []string{"/bin/cat"}, "tty": true, "timeout_ms": 300000})
	b, e := f.c.Run(ctx, launch)
	if e != nil {
		t.Fatal(e)
	}
	var j struct {
		ID  string `json:"job_id"`
		Ref string `json:"process_ref"`
	}
	if json.Unmarshal(b, &j) != nil || j.ID == "" {
		t.Fatal(string(b))
	}
	f.c.link.close()
	if e = f.c.Reconnect(ctx); e != nil {
		t.Fatal(e)
	}
	input := f.tool("job_input", "input", map[string]string{"job_id": j.ID, "process_ref": j.Ref, "chars": "hello\n"})
	if _, e = f.c.Run(ctx, input); e != nil {
		t.Fatal(e)
	}
	b, e = f.c.Run(ctx, f.tool("job_output", "output", map[string]any{"job_id": j.ID, "process_ref": j.Ref, "cursor": 0, "wait_ms": 2000}))
	if e != nil || !bytes.Contains(b, []byte("hello")) {
		t.Fatal(string(b), e)
	}
	if _, e = f.c.Run(ctx, f.tool("job_stop", "stop", map[string]string{"job_id": j.ID, "process_ref": j.Ref, "reason": "done"})); e != nil {
		t.Fatal(e)
	}
	b, e = f.c.WaitJob(ctx, j.ID, j.Ref)
	if e != nil || !bytes.Contains(b, []byte("Stopped")) {
		t.Fatal(string(b), e)
	}
}
