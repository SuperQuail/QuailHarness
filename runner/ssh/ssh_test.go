package ssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestTransportPolicy(t *testing.T) {
	for _, h := range []string{"-oProxyCommand=unsafe", "user@host", "host:22", "host x", "host\n", "a/b", "a;cmd", "$(id)", ""} {
		if valid(Config{Host: h, Root: "/srv/a"}) {
			t.Fatal(h)
		}
	}
	if !valid(Config{Host: "dev-1", Root: "/srv/a b"}) {
		t.Fatal("alias")
	}
	args := arguments("dev-1")
	for _, a := range []string{"-T", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "-oClearAllForwardings=yes", "-oForwardAgent=no", "-oForwardX11=no", "-oControlPath=none", "--", "dev-1", `"$HOME/.local/bin/qh-runner" bridge`} {
		if !slices.Contains(args, a) {
			t.Fatal(a)
		}
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-oProxy") {
			t.Fatal(a)
		}
	}
	d := new(diagnostic)
	d.Write([]byte("private@host: Permission denied (secret)"))
	if d.reason != "SSH authentication failed" {
		t.Fatal(d.reason)
	}
	for _, b := range [][]byte{{1, 0, 0, 1}, {0, 0, 0, 0}, {0, 0, 0, 2, '{'}, {0, 0, 0, 3, '{', '}', 1}} {
		if readFrame(bytes.NewReader(b), new(request)) == nil {
			t.Fatal(b)
		}
	}
}

type fixture struct {
	c    *Client
	s    *service
	root string
}

func setup(t *testing.T) fixture {
	t.Helper()
	root := t.TempDir()
	r, err := local.New(local.Config{Root: root, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	s := newService(ctx, r, root, "identity", "", &journal{dir: t.TempDir()}, func() bool { _, e := r.WorkspaceRoot(ctx, core.WorkspaceRef{}); return e == nil })
	var wg sync.WaitGroup
	open := func() (io.ReadWriteCloser, error) {
		a, b := net.Pipe()
		wg.Go(func() { serve(ctx, map[string]*service{root: s}, b) })
		return a, nil
	}
	// Windows exercises the real local runner with a Windows temporary root.
	c := &Client{cfg: Config{Root: root}, meta: hello{Root: root, Version: protocol, Session: "0123456789abcdef", FrameLimit: maxFrame}, open: open}
	t.Cleanup(func() { c.Close(); cancel(); wg.Wait(); r.Close(); s.workers.Wait() })
	if err = c.Reconnect(ctx); err != nil {
		t.Fatal(err)
	}
	return fixture{c, s, root}
}
func (f fixture) tool(name, id string, args any) core.ToolContext {
	b, _ := json.Marshal(args)
	return core.ToolContext{Root: f.root, Mode: core.FullAccess, Scope: "scope", AllowBackground: true, CallID: "call-" + id, ActionID: id, TaskID: "task", RunID: "run", Call: core.ToolCall{Tool: core.ToolRef{Name: name}, Args: b}}
}
func TestReconnectAndUndo(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	c := f.c
	ref := core.WorkspaceRef{}
	if err := c.ValidateWorkspace(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(c.ValidateWorkspace(ctx, core.WorkspaceRef{ID: "other"}), core.ErrDenied) {
		t.Fatal("foreign ref")
	}
	a, err := c.CaptureCheckpoint(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	tc := f.tool("write_file", "write", map[string]string{"path": "note", "content": "once", "expected_version": "absent"})
	data, err := c.Run(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	c.link.close()
	if err = c.Reconnect(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := c.Reconcile(ctx, "write")
	if err != nil || result.State != "Succeeded" || !bytes.Equal(result.Data, data) {
		t.Fatal(result, err)
	}
	again, err := c.Run(ctx, tc)
	if err != nil || !bytes.Equal(again, data) {
		t.Fatal(err)
	}
	tc.Call.Args = json.RawMessage(`{}`)
	if _, err = c.Run(ctx, tc); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	sets, err := c.ChangeSets(ctx, ref)
	if err != nil || len(sets) != 1 || sets[0].Before != a.ID {
		t.Fatal(sets, err)
	}
	b := sets[0].After
	content, err := c.ReadCheckpoint(ctx, b, "note")
	if err != nil || string(content) != "once" {
		t.Fatal(err)
	}
	p, err := c.PlanChange(ctx, ref, b, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := c.PreviewChange(ctx, p, nil)
	if err != nil || preview.ID != a.ID {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = c.ApplyChangeWithID(ctx, "undo", ref, p, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(filepath.Join(f.root, "note")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = c.Reconcile(ctx, "missing"); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
}
func TestGenerationAndIdentity(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	c := f.c
	for _, field := range []*string{&c.meta.Generation, &c.meta.Identity, &c.meta.Repository} {
		old := *field
		*field = "other"
		err := c.Reconnect(ctx)
		*field = old
		if !errors.Is(err, core.ErrConflict) {
			t.Fatal(err)
		}
	}
	c.meta.Root = "/not-allowed"
	if err := c.Reconnect(ctx); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
}

// Drop the reply after the server has durably committed the operation.
type lostReply struct {
	net.Conn
	writes int
}

func (d *lostReply) Write(b []byte) (int, error) {
	d.writes++
	if d.writes == 2 {
		d.Close()
		return 0, io.ErrClosedPipe
	}
	return d.Conn.Write(b)
}
func TestLostReceipt(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	c := f.c
	open := c.open
	finished := make(chan struct{})
	c.open = func() (io.ReadWriteCloser, error) {
		a, b := net.Pipe()
		go func() { defer close(finished); serve(f.s.ctx, map[string]*service{f.root: f.s}, &lostReply{Conn: b}) }()
		return a, nil
	}
	if err := c.Reconnect(ctx); err != nil {
		t.Fatal(err)
	}
	c.open = open
	tc := f.tool("write_file", "lost", map[string]string{"path": "once", "content": "first", "expected_version": "absent"})
	if _, err := c.Run(ctx, tc); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	<-finished
	if err := c.Reconnect(ctx); err != nil {
		t.Fatal(err)
	}
	r, e := c.Reconcile(ctx, "lost")
	if e != nil || r.State != "Succeeded" {
		t.Fatal(r, e)
	}
	if e = os.Remove(filepath.Join(f.root, "once")); e != nil {
		t.Fatal(e)
	}
	if _, e = c.Run(ctx, tc); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(f.root, "once")); !os.IsNotExist(e) {
		t.Fatal("replayed mutation")
	}
}
func TestRestartUnknown(t *testing.T) {
	j := journal{dir: t.TempDir()}
	if err := j.save("op-"+key("unconfirmed"), record{Action: "unconfirmed", State: "started"}); err != nil {
		t.Fatal(err)
	}
	after := journal{dir: j.dir}
	if err := after.scan(); err != nil {
		t.Fatal(err)
	}
	got := after.do(hello{}, request{Method: "apply"}, "different", "", func() response { t.Fatal("new write accepted"); return response{} })
	if !errors.Is(got.err(), core.ErrOutcomeUnknown) {
		t.Fatal(got)
	}
}
func TestSSHJobHelper(t *testing.T) {
	if !slices.Contains(os.Args, "--ssh-helper") {
		return
	}
	os.Stdout.WriteString("started\n")
	time.Sleep(25 * time.Second)
}
func TestLeaseStopsDisconnectedJob(t *testing.T) {
	f := setup(t)
	c := f.c
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tc := f.tool("exec_command", "long", map[string]any{"argv": []string{exe, "-test.run=^TestSSHJobHelper$", "--", "--ssh-helper"}, "background": true, "timeout_ms": 60000})
	data, err := c.Run(ctx, tc)
	if err != nil {
		t.Fatal(err)
	}
	var job struct {
		ID  string `json:"job_id"`
		Ref string `json:"process_ref"`
	}
	if json.Unmarshal(data, &job) != nil || job.ID == "" {
		t.Fatal(string(data))
	}
	c.link.close()
	if err = c.Reconnect(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := c.Run(ctx, f.tool("job_output", "observe", map[string]any{"job_id": job.ID, "process_ref": job.Ref, "wait_ms": 3000, "cursor": 0}))
	if err != nil || !bytes.Contains(out, []byte("started")) {
		t.Fatal(string(out), err)
	}
	c.link.close()
	f.s.mu.Lock()
	l := f.s.sessions[c.meta.Session]
	l.until = time.Now()
	l.timer.Reset(time.Millisecond)
	f.s.mu.Unlock()
	select {
	case <-l.ctx.Done():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = c.Reconnect(ctx); err != nil {
		t.Fatal(err)
	}
	exit, err := c.WaitJob(ctx, job.ID, job.Ref)
	if err != nil || !bytes.Contains(exit, []byte(`"Stopped"`)) {
		t.Fatal(string(exit), err)
	}
}
func TestGitRootRequiresRemoteReadCapability(t *testing.T) {
	c := &Client{meta: hello{Capabilities: []string{"files"}}}
	if _, err := c.GitRoot(t.Context(), core.WorkspaceRef{}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("GitRoot without git-read = %v", err)
	}
}

func TestTemporaryGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	f := setup(t)
	ctx := t.Context()
	for _, args := range [][]string{{"init", "--quiet"}, {"-c", "user.name=Test", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + t.TempDir(), "commit", "--allow-empty", "-m", "init"}} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", f.root}, args...)...)
		cmd.Dir = f.root
		cmd.Env = append(os.Environ(), "GIT_DIR="+filepath.Join(f.root, ".git"), "GIT_WORK_TREE="+f.root, "GIT_INDEX_FILE="+filepath.Join(f.root, ".git", "index"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(string(b), e)
		}
	}
	ref := core.WorkspaceRef{}
	if root, err := f.c.GitRoot(ctx, ref); err != nil || root != f.c.Root() {
		t.Fatalf("GitRoot = %q, %v", root, err)
	}
	if _, err := f.c.GitRoot(ctx, core.WorkspaceRef{ID: "other"}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("foreign GitRoot = %v", err)
	}
	v, e := f.c.GitStatus(ctx, ref)
	if e != nil || v.Head == "" {
		t.Fatal(v, e)
	}
	if log, e := f.c.GitLog(ctx, ref, 1); e != nil || len(log) != 1 {
		t.Fatal(log, e)
	}
	if branches, e := f.c.GitBranches(ctx, ref); e != nil || len(branches) != 1 {
		t.Fatal(branches, e)
	}
	if _, e := f.c.GitDiff(ctx, ref, local.GitDiffOptions{}); e != nil {
		t.Fatal(e)
	}
}
