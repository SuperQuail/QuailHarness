package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func manager(t *testing.T, c Config) *Manager {
	t.Helper()
	m, err := Open(t.Context(), c)
	check(t, err)
	t.Cleanup(func() { check(t, m.Close()) })
	return m
}
func register(t *testing.T, m *Manager, in OpenInput) Workspace {
	t.Helper()
	w, err := m.OpenWorkspace(t.Context(), in)
	check(t, err)
	return w
}
func engine(t *testing.T, m *Manager, w Workspace) *app.Engine {
	t.Helper()
	e, err := m.Engine(t.Context(), w.ID)
	check(t, err)
	return e
}

func TestIsolation(t *testing.T) {
	ctx := t.Context()
	cfg := Config{DataDir: t.TempDir(), Engine: app.Config{Root: "wrong", DataDir: "wrong", Store: app.NewMemoryStore(), Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{}, nil })}}
	m := manager(t, cfg)
	if second, err := Open(ctx, cfg); err == nil {
		second.Close()
		t.Fatal("double owner")
	}
	a := register(t, m, OpenInput{Root: t.TempDir()})
	b := register(t, m, OpenInput{Root: t.TempDir(), ProjectID: a.ProjectID})
	if a.RepositoryID != "" || a.NodeID != b.NodeID || a.ID == b.ID || a.Identity == b.Identity {
		t.Fatal(a, b)
	}
	ea, eb := engine(t, m, a), engine(t, m, b)
	if ea == eb || engine(t, m, a) != ea {
		t.Fatal("engine sharing")
	}
	_, err := ea.Sessions().Create(ctx, app.SessionConfig{ID: "only-a"})
	check(t, err)
	if _, err = eb.Sessions().Get(ctx, "only-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	check(t, m.SetDefault(ctx, a.ProjectID, b.ID, 1))
	if m.RenameProject(ctx, a.ProjectID, "old", 1) == nil {
		t.Fatal("lost update")
	}
	check(t, m.RenameProject(ctx, a.ProjectID, "new", 2))
	r, err := m.Runner(ctx, a.ID)
	check(t, err)
	tc := core.ToolContext{Root: b.Root, Scope: "test", Mode: core.FullAccess, TaskID: "task", CallID: "file", ActionID: "file"}
	tc.Call.Tool.Name = "write_file"
	tc.Call.Args = json.RawMessage(`{"path":"note","content":"ok","expected_version":"absent"}`)
	if _, err = r.Run(ctx, tc); err == nil {
		t.Fatal("cross-root write")
	}
	tc.Root = a.Root
	tc.ActionID = "write"
	_, err = r.Run(ctx, tc)
	check(t, err)
	snap, err := r.(*local.Runner).CaptureCheckpoint(ctx, core.WorkspaceRef{})
	check(t, err)
	exe, err := os.Executable()
	check(t, err)
	tc.Call.Tool.Name = "exec_command"
	tc.ActionID = "cmd"
	tc.CallID = "cmd"
	tc.Call.Args, _ = json.Marshal(map[string]any{"argv": []string{exe, "-test.run=^TestHelper$", "--", "workbench-child"}})
	out, err := r.Run(ctx, tc)
	check(t, err)
	if !strings.Contains(string(out), "root-ok") {
		t.Fatal(string(out))
	}
	check(t, m.Close())
	if _, err = m.Engine(ctx, a.ID); err == nil {
		t.Fatal("closed")
	}
	m = manager(t, cfg)
	p, err := m.ListProjects(ctx)
	check(t, err)
	if len(p) != 1 || p[0].Name != "new" || p[0].DefaultWorkspaceID != b.ID {
		t.Fatal(p)
	}
	_, err = engine(t, m, a).Sessions().Get(ctx, "only-a")
	check(t, err)
	if _, err = engine(t, m, b).Sessions().Get(ctx, "only-a"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	r, err = m.Runner(ctx, a.ID)
	check(t, err)
	data, err := r.(*local.Runner).ReadCheckpoint(ctx, snap.ID, "note")
	check(t, err)
	if string(data) != "ok" {
		t.Fatal(string(data))
	}
	files, err := os.ReadDir(b.Root)
	check(t, err)
	if len(files) != 0 {
		t.Fatal(files)
	}
}
func TestHelper(t *testing.T) {
	if os.Args[len(os.Args)-1] == "workbench-child" {
		data, err := os.ReadFile("note")
		check(t, err)
		if string(data) == "ok" {
			println("root-ok")
		}
	}
}

func TestTerminal(t *testing.T) {
	m := manager(t, Config{DataDir: t.TempDir()})
	w := register(t, m, OpenInput{Root: t.TempDir()})
	check(t, os.WriteFile(filepath.Join(w.Root, "note"), []byte("ok"), 0600))
	ctx := t.Context()
	r, err := m.Runner(ctx, w.ID)
	check(t, err)
	exe, err := os.Executable()
	check(t, err)
	tc := core.ToolContext{Root: w.Root, Mode: core.FullAccess, Scope: "tty", TaskID: "task", AllowBackground: true, ActionID: "pty", CallID: "pty"}
	tc.Call.Tool.Name = "exec_command"
	tc.Call.Args, _ = json.Marshal(map[string]any{"argv": []string{exe, "-test.run=^TestHelper$", "--", "workbench-child"}, "tty": true})
	raw, err := r.Run(ctx, tc)
	check(t, err)
	var job struct {
		ID  string `json:"job_id"`
		Ref string `json:"process_ref"`
	}
	check(t, json.Unmarshal(raw, &job))
	if job.ID == "" {
		t.Fatal(string(raw))
	}
	raw, err = r.(*local.Runner).WaitJob(ctx, job.ID, job.Ref)
	check(t, err)
	if !strings.Contains(string(raw), "root-ok") {
		t.Fatal(string(raw))
	}
}

func TestStateReplacement(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	m := manager(t, Config{DataDir: state})
	w := register(t, m, OpenInput{Root: t.TempDir()})
	if err := os.Rename(state, state+"-old"); err != nil {
		if !errors.Is(err, os.ErrPermission) {
			t.Fatal(err)
		}
		// Windows 在锁句柄存活期间直接拒绝重命名。
		check(t, m.checkState())
		check(t, m.Close())
		check(t, os.Rename(state, state+"-old"))
		return
	}
	check(t, os.Mkdir(state, 0700))
	if _, err := m.Engine(t.Context(), w.ID); err == nil {
		t.Fatal("accepted new state")
	}
	if err := m.RenameProject(t.Context(), w.ProjectID, "other", 1); err == nil {
		t.Fatal("wrote to new state")
	}
}

func TestBinding(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	cfg := Config{DataDir: filepath.Join(base, "state")}
	m := manager(t, cfg)
	root := filepath.Join(base, "source")
	sub := filepath.Join(root, "sub")
	check(t, os.MkdirAll(sub, 0700))
	a := register(t, m, OpenInput{Root: root})
	other := register(t, m, OpenInput{Root: t.TempDir()})
	if m.SetDefault(ctx, a.ProjectID, other.ID, 1) == nil {
		t.Fatal("foreign default")
	}
	for _, in := range []OpenInput{{Root: base}, {Root: sub}, {Root: root, ProjectID: other.ProjectID}, {Root: cfg.DataDir}, {Root: filepath.Join(cfg.DataDir, "workbench.lock")}, {Root: root, ProjectID: "unknown"}, {Root: "/", Host: "dev"}, {Root: "/tmp", Host: "-o"}} {
		if _, err := m.OpenWorkspace(ctx, in); err == nil {
			t.Fatal(in)
		}
	}
	link := filepath.Join(base, "link")
	if os.Symlink(root, link) == nil && register(t, m, OpenInput{Root: link}) != a {
		t.Fatal("alias")
	}
	check(t, m.Close())
	check(t, os.Rename(root, root+"-old"))
	check(t, os.Mkdir(root, 0700))
	m = manager(t, cfg)
	if _, err := m.Engine(ctx, a.ID); err == nil {
		t.Fatal("replacement")
	}
	for _, dir := range []string{root, root + "-old"} {
		if _, err := m.OpenWorkspace(ctx, OpenInput{Root: dir}); err == nil {
			t.Fatal(dir)
		}
	}
}

func TestConcurrent(t *testing.T) {
	m := manager(t, Config{DataDir: t.TempDir()})
	root := t.TempDir()
	var wg sync.WaitGroup
	engines := make(chan *app.Engine, 12)
	for range cap(engines) {
		wg.Go(func() {
			w, err := m.OpenWorkspace(t.Context(), OpenInput{Root: root})
			if err != nil {
				t.Error(err)
				return
			}
			e, err := m.Engine(t.Context(), w.ID)
			if err != nil {
				t.Error(err)
				return
			}
			engines <- e
		})
	}
	wg.Wait()
	close(engines)
	first := <-engines
	for e := range engines {
		if first != e {
			t.Fatal("double activation")
		}
	}
	ws, err := m.ListWorkspaces(t.Context())
	check(t, err)
	if len(ws) != 1 {
		t.Fatal(ws)
	}
}

func TestGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "main")
	linked := filepath.Join(dir, "linked")
	clone := filepath.Join(dir, "clone")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "user.name=test", "-c", "user.email=local@example.invalid"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(gitEnv(), "GIT_ALLOW_PROTOCOL=file")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	git("init", root)
	git("-C", root, "commit", "--allow-empty", "-m", "init")
	git("-C", root, "worktree", "add", "--detach", linked)
	git("clone", "--local", root, clone)
	m := manager(t, Config{DataDir: t.TempDir()})
	a := register(t, m, OpenInput{Root: root})
	b := register(t, m, OpenInput{Root: linked})
	c := register(t, m, OpenInput{Root: clone})
	if a.RepositoryID == "" || a.RepositoryID != b.RepositoryID || a.ProjectID != b.ProjectID || a.RepositoryID == c.RepositoryID {
		t.Fatal(a, b, c)
	}
	repos, err := m.ListRepositories(t.Context())
	check(t, err)
	if len(repos) != 2 {
		t.Fatal(repos)
	}
	for _, w := range []Workspace{a, b, c} {
		engine(t, m, w)
	}
}

type fakeRemote struct {
	core.Runner
	root, id, repo string
	closed         bool
	change         bool
}

func (f *fakeRemote) Root() string         { return f.root }
func (f *fakeRemote) Identity() string     { return f.id }
func (f *fakeRemote) RepositoryID() string { return f.repo }
func (f *fakeRemote) Close() error         { f.closed = true; return nil }
func (f *fakeRemote) Reconnect(context.Context) error {
	if f.change {
		f.id = "different"
	}
	return nil
}
func TestRemote(t *testing.T) {
	ctx := t.Context()
	var last Workspace
	var client *fakeRemote
	cfg := Config{DataDir: t.TempDir(), Remote: func(_ context.Context, w Workspace) (Remote, error) {
		last = w
		client = &fakeRemote{root: "/srv/data", id: "host-account-directory", repo: "common"}
		return client, nil
	}}
	m := manager(t, cfg)
	w := register(t, m, OpenInput{Host: "dev", Root: "/alias"})
	if last.Identity != "" || w.Identity == "" || w.Root != "/srv/data" {
		t.Fatal(w, last)
	}
	r, err := m.Runner(ctx, w.ID)
	check(t, err)
	c := m.engineConfig(w, r, cfg.DataDir)
	if c.Root != w.Root || c.Runner != client || !c.GitTools || !contains(cfg.DataDir, c.DataDir) {
		t.Fatal(c)
	}
	check(t, m.Close())
	if !client.closed {
		t.Fatal("leaked")
	}
	m = manager(t, cfg)
	check(t, m.Reconnect(ctx, w.ID))
	if last != w {
		t.Fatal(last)
	}
	client.change = true
	if err = m.Reconnect(ctx, w.ID); err == nil || !client.closed {
		t.Fatal("changed identity")
	}
	check(t, m.Close())
	cfg.Remote = func(context.Context, Workspace) (Remote, error) {
		return &fakeRemote{root: w.Root, id: w.Identity, repo: "other"}, nil
	}
	m = manager(t, cfg)
	if _, err = m.Runner(ctx, w.ID); err == nil {
		t.Fatal("changed repository")
	}
}
