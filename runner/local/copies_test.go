package local

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/superquail/quailharness/core"
)

func copiesRunner(t *testing.T, cfg Config) *Runner {
	t.Helper()
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

func TestCopiesOffline(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ctx := t.Context()
	cfg := Config{Root: t.TempDir(), StateDir: t.TempDir(), Copies: true}
	r := copiesRunner(t, cfg)
	if !r.WorktreesEnabled() {
		t.Fatal("delegation disabled")
	}
	main := core.ToolContext{Root: r.cfg.Root, Mode: core.WorkspaceWrite, TaskID: "main", LeaseID: "main-lease", LeaseEpoch: 1}
	checkWorkspace(t, r, tool(main, "exec_command", map[string]any{"argv": []string{"blocked"}}), "deny")
	if _, err := r.ListWorktrees(ctx); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
	seed := filepath.Join(main.Root, "seed")
	if err := os.WriteFile(seed, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	base, err := r.WorkspaceBase(ctx, main.Workspace)
	if err != nil || !strings.HasPrefix(base, "snapshot:") {
		t.Fatal(base, err)
	}
	if err = os.WriteFile(seed, []byte("after"), 0600); err != nil {
		t.Fatal(err)
	}
	var children [2]core.ToolContext
	var wg sync.WaitGroup
	for i, id := range []string{"alpha", "beta"} {
		wg.Go(func() {
			ref, err := r.CreateWorkspace(ctx, id, base)
			if err != nil {
				t.Error(err)
				return
			}
			path, err := r.WorkspaceRoot(ctx, ref)
			if err != nil {
				t.Error(err)
				return
			}
			child := main
			child.TaskID, child.Workspace, child.Root = id, ref, path
			view, err := r.route(ctx, child)
			if err != nil || !view.cfg.Sandbox || view.owner(child).Workspace != ref || checkpointInside(main.Root, path) {
				t.Errorf("unsafe route %q: %v", path, err)
				return
			}
			if _, err = r.Run(ctx, treeWrite(child, "note")); err != nil {
				t.Error(err)
				return
			}
			children[i] = child
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	read := func(path, want string) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil || string(b) != want {
			t.Fatalf("%s got %q, %v", path, b, err)
		}
	}
	read(seed, "after")
	if _, err = os.Stat(filepath.Join(main.Root, "note")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, child := range children {
		read(filepath.Join(child.Root, "seed"), "before")
		read(filepath.Join(child.Root, "note"), child.TaskID)
		for _, path := range []string{"../record.json", ".git/config", ".agents/worktrees/child"} {
			if _, err := r.Run(ctx, treeWrite(child, path)); err == nil {
				t.Errorf("allowed %s", path)
			}
		}
	}
	a, b := children[0], children[1]
	wrong := a
	wrong.Root = b.Root
	if _, err = r.route(ctx, wrong); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err = r.CreateWorkspace(ctx, "alpha", base); err == nil {
		t.Fatal("duplicate")
	}
	read(filepath.Join(a.Root, "note"), "alpha")
	nested := treeChild(t, r, a, "nested")
	read(filepath.Join(nested.Root, "note"), "alpha")
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := copiesRunner(t, cfg)
	if err = reopened.ValidateWorkspace(ctx, a.Workspace); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []core.WorkspaceRef{{ID: "alpha", Version: b.Workspace.Version}, {ID: "alpha", Version: a.Workspace.Version, NodeID: "remote"}, {ID: "../alpha", Version: a.Workspace.Version}} {
		if err = reopened.ValidateWorkspace(ctx, ref); err == nil {
			t.Fatal(ref)
		}
	}
	if err = os.Rename(b.Root, b.Root+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(b.Root, 0700); err != nil {
		t.Fatal(err)
	}
	if err = reopened.ValidateWorkspace(ctx, b.Workspace); err == nil {
		t.Fatal("accepted replaced directory")
	}
	if err = os.WriteFile(filepath.Join(filepath.Dir(a.Root), "record.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = reopened.ValidateWorkspace(ctx, a.Workspace); err == nil {
		t.Fatal("accepted modified record")
	}
}

func TestCopiesFailClosed(t *testing.T) {
	ctx := t.Context()
	root, state := t.TempDir(), t.TempDir()
	for _, cfg := range []Config{{Root: root, Copies: true}, {Root: root, Copies: true, StateDir: state, Worktrees: true}, {Root: root, Copies: true, StateDir: filepath.Join(root, "state")}} {
		if r, err := New(cfg); err == nil {
			r.Close()
			t.Fatal(cfg)
		}
	}
	// Keep Git lookup available here. The worktree package caches the first
	// lookup for the life of the process. This empty directory has no HEAD.
	git := copiesRunner(t, Config{Root: root, Worktrees: true})
	if _, err := git.WorkspaceBase(ctx, core.WorkspaceRef{}); err == nil {
		t.Fatal("Git fallback")
	}
	r := copiesRunner(t, Config{Root: root, StateDir: state, Copies: true})
	base, err := r.WorkspaceBase(ctx, core.WorkspaceRef{})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][2]string{{"../bad", base}, {"bad", strings.TrimPrefix(base, "snapshot:")}, {"missing", "snapshot:" + strings.Repeat("0", 64)}} {
		if _, err = r.CreateWorkspace(ctx, args[0], args[1]); err == nil {
			t.Fatal(args)
		}
	}
	foreign := filepath.Join(state, "copies", "foreign")
	if err = os.MkdirAll(foreign, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = r.CreateWorkspace(ctx, "foreign", base); err == nil {
		t.Fatal("reused foreign directory")
	}
	if files, err := os.ReadDir(foreign); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestCopiesCheckpointOnlyRoot(t *testing.T) {
	r := copiesRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir()})
	ctx := t.Context()
	if path, err := r.WorkspaceRoot(ctx, core.WorkspaceRef{}); err != nil || path != r.cfg.Root {
		t.Fatal(path, err)
	}
	if _, err := r.WorkspaceRoot(ctx, core.WorkspaceRef{ID: "child"}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := r.WorkspaceBase(ctx, core.WorkspaceRef{}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
	plain := copiesRunner(t, Config{Root: t.TempDir()})
	if _, err := plain.WorkspaceRoot(ctx, core.WorkspaceRef{}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestCopiesPoolLink(t *testing.T) {
	r := copiesRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir(), Copies: true})
	outside := t.TempDir()
	link := filepath.Join(r.cfg.StateDir, "copies")
	if err := os.Symlink(outside, link); err != nil {
		if runtime.GOOS != "windows" {
			t.Skip(err)
		}
		cmd := exec.CommandContext(t.Context(), "cmd.exe", "/d", "/c", "mklink", "/J", link, outside)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("junction unavailable: %s %v", out, err)
		}
	}
	base, err := r.WorkspaceBase(t.Context(), core.WorkspaceRef{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.CreateWorkspace(t.Context(), "alpha", base); err == nil {
		t.Fatal("accepted pool symlink")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}
