package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestWorkspaceAbsoluteBroker(t *testing.T) {
	r, tc := fixture(t)
	tc.Mode = core.WorkspaceWrite
	file := filepath.Join(tc.Root, "note")
	if err := os.WriteFile(file, []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	read := tool(tc, "read_file", map[string]any{"path": file})
	if _, external, err := r.PrepareRead(t.Context(), read); external || err != nil {
		t.Fatal(external, err)
	}
	if data, err := r.Run(t.Context(), read); err != nil || !strings.Contains(string(data), `"path":"note"`) {
		t.Fatal(string(data), err)
	}
	bad := tool(tc, "read_file", map[string]any{"path": tc.Root + "/dir/../note"})
	if target, _, err := r.PrepareRead(t.Context(), bad); target != (ReadTarget{}) || !errors.Is(err, core.ErrDenied) {
		t.Fatal(target, err)
	}
	if _, err := r.Run(t.Context(), bad); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
}

func TestWorkspaceAbsoluteRoutedCopy(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ctx := t.Context()
	r := copiesRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir(), Copies: true})
	seed := filepath.Join(r.cfg.Root, "seed")
	if err := os.WriteFile(seed, []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	base, err := r.WorkspaceBase(ctx, core.WorkspaceRef{})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := r.CreateWorkspace(ctx, "child", base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := r.WorkspaceRoot(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	tc := core.ToolContext{Root: root, Workspace: ref, Mode: core.ReadOnly, TaskID: "child", LeaseID: "lease", LeaseEpoch: 1}
	if data, err := r.Run(ctx, tool(tc, "list_dir", map[string]any{"path": root})); err != nil || !strings.Contains(string(data), "seed") {
		t.Fatal(string(data), err)
	}
	for _, path := range []string{seed, filepath.Join(root, ".git", "config"), filepath.Join(root, ".agents", "worktrees", "other")} {
		if _, err := r.Run(ctx, tool(tc, "read_file", map[string]any{"path": path})); !errors.Is(err, core.ErrDenied) {
			t.Error(path, err)
		}
	}
}
