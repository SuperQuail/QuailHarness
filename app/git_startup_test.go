package app

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type gitStartupProbe struct {
	*local.Runner
	roots, scans, other atomic.Int32
}

func (r *gitStartupProbe) GitRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	r.roots.Add(1)
	return r.Runner.GitRoot(ctx, ref)
}

func (r *gitStartupProbe) GitStatus(ctx context.Context, ref core.WorkspaceRef) (local.GitStatus, error) {
	r.scans.Add(1)
	return r.Runner.GitStatus(ctx, ref)
}

func (r *gitStartupProbe) GitDiff(context.Context, core.WorkspaceRef, local.GitDiffOptions) (string, error) {
	r.other.Add(1)
	return "", core.ErrUnsupported
}

func (r *gitStartupProbe) GitLog(context.Context, core.WorkspaceRef, int) ([]local.GitCommit, error) {
	r.other.Add(1)
	return nil, core.ErrUnsupported
}

func (r *gitStartupProbe) GitBranches(context.Context, core.WorkspaceRef) ([]local.GitBranch, error) {
	r.other.Add(1)
	return nil, core.ErrUnsupported
}

func TestGitOpenValidatesOnlyAndListDoesNoGit(t *testing.T) {
	root, r := gitFixture(t)
	probe := &gitStartupProbe{Runner: r}
	calls := make(agentTestModel)
	ctx := t.Context()
	e := mustOpen(t, Config{DataDir: t.TempDir(), Runner: probe, Model: core.ModelFunc(calls.generate), GitTools: true, Policy: core.AuthorizeFunc(permitForTest)})
	check := func(scans int32) {
		t.Helper()
		if probe.roots.Load() != 1 || probe.scans.Load() != scans || probe.other.Load() != 0 {
			t.Fatalf("roots=%d scans=%d other=%d", probe.roots.Load(), probe.scans.Load(), probe.other.Load())
		}
	}
	check(0)
	s := mustCreate(t, e, SessionConfig{})
	for range 3 {
		page, err := e.Sessions().List(ctx, "", Page{})
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != s.ID {
			t.Fatalf("list = %+v, %v", page, err)
		}
		check(0)
	}
	writeGitFixture(t, root, "edited after listing")
	run, turn := startAgentRun(t, ctx, e, calls)
	v, err := e.GitStatus(ctx, run.TaskID)
	if err != nil || v.State != "Succeeded" || !strings.Contains(string(v.Data), "tracked.txt") {
		t.Fatalf("status = %+v, %v", v, err)
	}
	check(1)
	turn.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}
