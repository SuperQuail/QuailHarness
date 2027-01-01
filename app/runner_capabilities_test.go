package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Only the simulated target knows the backing directory. The engine must use
// the target's POSIX path even on Windows.
type targetRunner struct {
	*local.Runner
	root, resolved, status, identity, backing string
	invalid                                   bool
}

func (*targetRunner) Generation() string   { return "test-generation" }
func (*targetRunner) RepositoryID() string { return "test-repo" }
func (*targetRunner) Reconcile(context.Context, string) (core.ToolResult, error) {
	return core.ToolResult{}, core.ErrOutcomeUnknown
}
func (r *targetRunner) ApplyChangeWithID(ctx context.Context, id string, ref core.WorkspaceRef, p local.ChangePlan, resolutions map[string][]byte) (local.Snapshot, error) {
	if id == "" {
		return local.Snapshot{}, core.ErrInvalid
	}
	return r.Runner.ApplyChange(ctx, ref, p, resolutions)
}
func (r *targetRunner) Root() string     { return r.root }
func (r *targetRunner) Identity() string { return r.identity }
func (r *targetRunner) ValidateWorkspace(_ context.Context, ref core.WorkspaceRef) error {
	if r.invalid || ref != (core.WorkspaceRef{}) {
		return core.ErrDenied
	}
	return nil
}
func (r *targetRunner) WorkspaceRoot(context.Context, core.WorkspaceRef) (string, error) {
	return r.resolved, nil
}
func (r *targetRunner) GitRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	_, err := r.Runner.GitRoot(ctx, ref)
	return r.status, err
}
func (r *targetRunner) GitStatus(ctx context.Context, ref core.WorkspaceRef) (local.GitStatus, error) {
	v, err := r.Runner.GitStatus(ctx, ref)
	v.Root = r.status
	return v, err
}
func (r *targetRunner) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if tc.Root != r.root || tc.LeaseID == "" || tc.LeaseEpoch <= 0 || tc.Workspace != (core.WorkspaceRef{}) {
		return nil, core.ErrDenied
	}
	tc.Root = r.backing
	return r.Runner.Run(ctx, tc)
}

func newTargetRunner(t *testing.T) *targetRunner {
	t.Helper()
	dir := t.TempDir()
	fixtureGit(t, dir, "init", "-q")
	fixtureGit(t, dir, "commit", "--allow-empty", "-qm", "initial")
	r, err := local.New(local.Config{Root: dir, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	root := "/srv/quail/" + uid()
	return &targetRunner{Runner: r, root: root, resolved: root, status: root, identity: "host-a", backing: dir}
}

func TestFixedRunnerToolsAndRecovery(t *testing.T) {
	ctx := t.Context()
	r := newTargetRunner(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Runner: r, Root: r.root, Policy: core.AuthorizeFunc(permitForTest), GitTools: true, Mode: core.WorkspaceWrite, Toolset: toolset.Only("write_file"), Model: core.ModelFunc(calls.generate)})
	run, turn := startAgentRun(t, ctx, e, calls)
	if v, err := e.GitStatus(ctx, run.TaskID); err != nil || v.State != "Succeeded" {
		t.Fatal(v, err)
	}
	if v, err := e.GitDiff(ctx, run.TaskID, false); err != nil || v.State != "Succeeded" {
		t.Fatal(v, err)
	}
	if v, err := e.GitLog(ctx, run.TaskID, 1); err != nil || len(v) != 1 {
		t.Fatal(v, err)
	}
	if v, err := e.GitBranches(ctx, run.TaskID); err != nil || len(v) != 1 {
		t.Fatal(v, err)
	}
	turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("edit", "write_file", `{"path":"a","content":"saved"}`)}}
	calls.next(t, ctx, false).answer <- core.Reply{Text: "done"}
	if v, err := e.Runs().Wait(ctx, run.ID); err != nil || v.State != "Succeeded" {
		t.Fatal(v, err)
	}
	q := RollbackRequest{TaskID: run.TaskID}
	cp, err := e.SaveFileCheckpoint(ctx, q, "saved")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := e.Rollback(ctx, q, nil, nil); err != nil || v.State != "Applied" {
		t.Fatal(v, err)
	}
	file := filepath.Join(r.backing, "a")
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if v, err := e.Redo(ctx, q, nil, nil); err != nil || v.State != "Applied" {
		t.Fatal(v, err)
	}
	if err := os.WriteFile(file, []byte("later"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := e.PreviewFileRestore(ctx, q, cp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.RestoreFileCheckpoint(ctx, q, cp.ID, cp.SnapshotID); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err = e.RestoreFileCheckpoint(ctx, q, cp.ID, plan.Current); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "saved" {
		t.Fatal(string(data), err)
	}
	r.identity = "host-b"
	if _, err = e.PreviewFileRestore(ctx, q, cp.ID); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	r.resolved = "/other"
	if _, err = e.CaptureCheckpoint(ctx, q); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
}

func TestFixedRunnerRejectsWrongBinding(t *testing.T) {
	r := newTargetRunner(t)
	for _, change := range []func(*targetRunner){
		func(v *targetRunner) { v.root = "/other" },
		func(v *targetRunner) { v.resolved = "/other" },
		func(v *targetRunner) { v.status = "/other" },
		func(v *targetRunner) { v.identity = " " },
		func(v *targetRunner) { v.invalid = true },
		func(v *targetRunner) { v.root = "/srv/../other"; v.resolved = v.root; v.status = v.root },
		func(v *targetRunner) { v.root = "relative"; v.resolved = v.root; v.status = v.root },
	} {
		v := *r
		change(&v)
		if e, err := Open(t.Context(), Config{Runner: &v, Root: v.resolved, GitTools: true, Policy: core.AuthorizeFunc(permitForTest)}); err == nil {
			e.Close()
			t.Fatalf("accepted invalid target %+v", v)
		}
	}
}
