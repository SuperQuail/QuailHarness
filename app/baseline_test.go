package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestBaselineSiblingsAndNested(t *testing.T) {
	root, r := gitFixture(t)
	writeGitFixture(t, root, "staged")
	fixtureGit(t, root, "add", "tracked.txt")
	writeGitFixture(t, root, "first")
	if err := os.WriteFile(filepath.Join(root, "extra"), []byte("included"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := &local.BaselineOptions{IncludeUntracked: true, Paths: []string{"extra"}}
	ctx, e, calls := gitTestEngine(t, r, opts)
	opts.Paths[0] = "changed"
	run, _ := startAgentRun(t, ctx, e, calls)
	spawn := func(parent, want string) Child {
		t.Helper()
		child, err := e.Agents().Spawn(ctx, parent, SpawnOptions{Task: "edit"})
		if err != nil {
			t.Fatal(err)
		}
		calls.next(t, ctx, true)
		path, err := r.WorkspaceRoot(ctx, child.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		for name, expected := range map[string]string{"tracked.txt": want, "extra": "included"} {
			b, err := os.ReadFile(filepath.Join(path, name))
			if err != nil || string(b) != expected {
				t.Fatal(name, string(b), err)
			}
		}
		if staged := fixtureGit(t, path, "show", ":tracked.txt"); staged != "staged" {
			t.Fatal(staged)
		}
		return child
	}
	a := spawn(run.TaskID, "first")
	writeGitFixture(t, root, "later")
	spawn(run.TaskID, "first")
	path, err := r.WorkspaceRoot(ctx, a.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := e.ChildGitDiff(ctx, run.TaskID, a.TaskID); err != nil || v.State != "Succeeded" || !strings.Contains(string(v.Data), `"diff":""`) {
		t.Fatal(string(v.Data), v, err)
	}
	writeGitFixture(t, path, "nested")
	if v, err := e.ChildGitDiff(ctx, run.TaskID, a.TaskID); err != nil || v.State != "Succeeded" || !strings.Contains(string(v.Data), "-first") || !strings.Contains(string(v.Data), "+nested") || strings.Contains(string(v.Data), "original") {
		t.Fatal(string(v.Data), v, err)
	}
	spawn(a.TaskID, "nested")
}

type failingReplay struct {
	*local.Runner
	ids []string
}

func (r *failingReplay) ReplayBaseline(_ context.Context, _ core.WorkspaceRef, id string) error {
	r.ids = append(r.ids, id)
	return core.ErrConflict
}
func TestBaselineReplayFailure(t *testing.T) {
	root, runner := gitFixture(t)
	r := &failingReplay{Runner: runner}
	writeGitFixture(t, root, "initial edit")
	ctx, e, calls := gitTestEngine(t, r, &local.BaselineOptions{})
	run, _ := startAgentRun(t, ctx, e, calls)
	for range 2 {
		if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "edit"}); !errors.Is(err, core.ErrConflict) {
			t.Fatal(err)
		}
		writeGitFixture(t, root, "later edit")
	}
	if len(r.ids) != 2 || r.ids[0] == "" || r.ids[0] != r.ids[1] {
		t.Fatal(r.ids)
	}
	if children, err := e.Agents().List(ctx, run.TaskID); err != nil || len(children) != 0 {
		t.Fatal(children, err)
	}
}
