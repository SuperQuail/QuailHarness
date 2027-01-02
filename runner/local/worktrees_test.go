package local

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/superquail/quailharness/core"
)

func treeFixture(t *testing.T) (*Runner, core.ToolContext, core.ToolContext) {
	t.Helper()
	root := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=local", "-c", "user.email=test@example.invalid", "commit", "-qm", "initial", "--allow-empty"}} {
		cmd := exec.CommandContext(t.Context(), git, args...)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	r, err := New(Config{Root: root, Worktrees: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	main := core.ToolContext{Root: r.cfg.Root, Mode: core.WorkspaceWrite, TaskID: "main", LeaseID: "lease", LeaseEpoch: 1, Scope: "same"}
	return r, main, treeChild(t, r, main, "alpha")
}

func treeChild(t *testing.T, r *Runner, source core.ToolContext, id string) core.ToolContext {
	t.Helper()
	ctx := t.Context()
	base, err := r.WorkspaceBase(ctx, source.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := r.CreateWorkspace(ctx, id, base)
	if err != nil || ref.ID != id || ref.Version == "" || ref.NodeID != "" {
		t.Fatal(ref, err)
	}
	root, err := r.WorkspaceRoot(ctx, ref)
	if err != nil || root == source.Root || !filepath.IsAbs(root) {
		t.Fatal(root, err)
	}
	source.Root, source.Workspace, source.TaskID, source.LeaseID = root, ref, id, "lease-"+id
	return source
}

func treeWrite(tc core.ToolContext, path string) core.ToolContext {
	return tool(tc, "write_file", map[string]any{"path": path, "content": tc.TaskID, "expected_version": "absent"})
}

func TestWorktreeOptIn(t *testing.T) {
	r, tc := fixture(t)
	ctx := t.Context()
	if r.WorktreesEnabled() {
		t.Fatal("worktrees enabled by default")
	}
	if _, err := r.WorkspaceBase(ctx, core.WorkspaceRef{}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
	tc.Workspace = core.WorkspaceRef{ID: "alpha", Version: "fake"}
	tc.Mode = core.WorkspaceWrite
	cmd := tool(tc, "exec_command", map[string]any{"argv": shellArgs("echo bad")})
	checkWorkspace(t, r, cmd, "deny")
	if _, err := r.Run(ctx, treeWrite(tc, "blocked")); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
}

func TestWorktreeMain(t *testing.T) {
	r, err := New(Config{Root: t.TempDir(), Worktrees: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := t.Context()
	tc := core.ToolContext{Root: r.cfg.Root, Mode: core.WorkspaceWrite, TaskID: "task", LeaseID: "lease", LeaseEpoch: 1}
	for _, dir := range []string{".git", ".agents/worktrees/alpha"} {
		if err := os.MkdirAll(filepath.Join(tc.Root, dir), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Run(ctx, treeWrite(tc, dir+"/blocked")); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
	}
	if _, err := r.Run(ctx, treeWrite(tc, "ordinary")); err != nil {
		t.Fatal(err)
	}
	cmd := tool(tc, "exec_command", map[string]any{"argv": shellArgs("echo bad > blocked")})
	checkWorkspace(t, r, cmd, "deny")
	for _, mode := range []core.AccessMode{core.FullAccess, core.AutoApprove, core.WorkspaceWrite} {
		cmd.Mode = mode
		if _, err := r.Run(ctx, cmd); !errors.Is(err, core.ErrDenied) {
			t.Fatal(mode, err)
		}
	}
	if _, err := os.Stat(filepath.Join(tc.Root, "blocked")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestWorktreeRouting(t *testing.T) {
	r, main, a := treeFixture(t)
	b := treeChild(t, r, a, "beta")
	ctx := t.Context()
	var wg sync.WaitGroup
	for _, tc := range []core.ToolContext{main, a, b} {
		tc.ActionID, tc.CallID = tc.TaskID, "call"
		for range 2 {
			wg.Go(func() {
				if _, err := r.Run(ctx, treeWrite(tc, "note")); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	for _, tc := range []core.ToolContext{main, a, b} {
		if got, err := os.ReadFile(filepath.Join(tc.Root, "note")); err != nil || string(got) != tc.TaskID {
			t.Fatal(tc.Root, string(got), err)
		}
		if result, err := r.Reconcile(ctx, tc.TaskID); err != nil || result.State != "Succeeded" {
			t.Fatal(result, err)
		}
	}
	other := b
	other.TaskID, other.LeaseID, other.CallID, other.ActionID = a.TaskID, a.LeaseID, "call", a.TaskID
	if _, err := r.Run(ctx, treeWrite(other, "note")); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	for _, path := range []string{".git/blocked", ".agents/worktrees/alpha/blocked"} {
		if _, err := r.Run(ctx, treeWrite(main, path)); !errors.Is(err, core.ErrDenied) {
			t.Fatal(path, err)
		}
		if _, err := os.Stat(filepath.Join(main.Root, path)); !os.IsNotExist(err) {
			t.Fatal(path, err)
		}
	}
}

func TestWorktreePolicy(t *testing.T) {
	r, main, a := treeFixture(t)
	ctx := t.Context()
	cmd := tool(a, "exec_command", map[string]any{"argv": shellArgs("echo ok")})
	checkWorkspace(t, r, cmd, "allow")
	for _, change := range []func(*core.ToolContext){
		func(c *core.ToolContext) { c.Root = main.Root },
		func(c *core.ToolContext) { c.Workspace.Version += "x" },
		func(c *core.ToolContext) { c.Workspace.NodeID = "other" },
		func(c *core.ToolContext) { c.TaskID = " " },
		func(c *core.ToolContext) { c.LeaseID = "" },
		func(c *core.ToolContext) { c.LeaseEpoch = 0 },
		func(c *core.ToolContext) { c.WorkspaceEscalated = true },
		func(c *core.ToolContext) { c.Root, c.Workspace = main.Root, main.Workspace },
	} {
		bad := cmd
		change(&bad)
		checkWorkspace(t, r, bad, "deny")
		if _, err := r.Run(ctx, bad); !errors.Is(err, core.ErrDenied) {
			t.Fatal(bad, err)
		}
	}
	for _, args := range []map[string]any{
		{"argv": shellArgs("echo bad > ../blocked")},
		{"argv": shellArgs("echo ok"), "sandbox_permissions": "require_escalated", "justification": "host write"},
	} {
		bad := tool(a, "exec_command", args)
		checkWorkspace(t, r, bad, "deny")
		if _, err := r.Run(ctx, bad); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(a.Root, ".git")); err != nil {
		t.Fatal(err)
	}
	checkWorkspace(t, r, cmd, "deny")
	if _, err := r.Run(ctx, treeWrite(a, "bad")); err == nil {
		t.Fatal("cached checkout survived removal of Git identity")
	}
}

func TestWorktreeSandboxJob(t *testing.T) {
	r, _, a := treeFixture(t)
	a.Mode, a.AllowBackground = core.FullAccess, true
	script := `echo ok > inside; echo bad > "$PWD/../blocked"`
	if runtime.GOOS == "windows" {
		script = `(echo ok)>inside & (echo bad)>"%CD%\..\blocked"`
	}
	ctx := t.Context()
	data, err := r.Run(ctx, tool(a, "exec_command", map[string]any{"argv": shellArgs(script), "background": true}))
	if errors.Is(err, core.ErrSandboxUnavailable) {
		t.Skip(err)
	}
	v := parse(t, data, err)
	if !bytes.Contains(data, []byte(`"sandboxed":true`)) || v.ID == "" || v.Ref == "" {
		t.Fatal(string(data))
	}
	data, err = r.WaitJob(ctx, v.ID, v.Ref)
	if err != nil || bytes.Contains(data, []byte("require_escalated")) {
		t.Fatal(string(data), err)
	}
	if _, err := os.Stat(filepath.Join(a.Root, "inside")); err != nil {
		t.Fatal(string(data), err)
	}
	if _, err := os.Stat(filepath.Join(a.Root, "..", "blocked")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	out := tool(a, "job_output", map[string]any{"job_id": v.ID, "process_ref": v.Ref})
	if _, err := r.Run(ctx, out); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		bad := out
		switch i {
		case 0:
			bad.TaskID += "x"
		case 1:
			bad.LeaseID += "x"
		case 2:
			bad.LeaseEpoch++
		}
		if _, err := r.Run(ctx, bad); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
	}
}

func TestWorktreeClose(t *testing.T) {
	r, _, a := treeFixture(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := r.ValidateWorkspace(t.Context(), a.Workspace); err != nil && !errors.Is(err, os.ErrClosed) {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := r.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := r.Run(t.Context(), treeWrite(a, "late")); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}
