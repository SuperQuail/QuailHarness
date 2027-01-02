package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func gitFixture(t *testing.T) (string, *local.Runner) {
	t.Helper()
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	writeGitFixture(t, root, "original")
	fixtureGit(t, root, "add", "tracked.txt")
	fixtureGit(t, root, "commit", "-qm", "initial")
	r, err := local.New(local.Config{Root: root, StateDir: t.TempDir(), Worktrees: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return root, r
}
func writeGitFixture(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func gitTestEngine(t *testing.T, r core.Runner, opts *local.BaselineOptions) (context.Context, *Engine, agentTestModel) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	t.Cleanup(cancel)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Runner: r, Policy: core.AuthorizeFunc(permitForTest), Mode: core.WorkspaceWrite, Toolset: toolset.Coding().With(toolset.Delegation), GitTools: true, InheritBaseline: opts, MaxDepth: 2})
	return ctx, e, calls
}

func TestGitQueriesAndChildScope(t *testing.T) {
	root, r := gitFixture(t)
	writeGitFixture(t, root, "parent-only")
	ctx, e, calls := gitTestEngine(t, r, nil)
	run, parent := startAgentRun(t, ctx, e, calls)
	parent.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("status", "git_status", `{}`), callForTest("diff", "git_diff", `{}`)}}
	next := calls.next(t, ctx, false)
	if data := string(raw(next.req.Messages)); !strings.Contains(data, "tracked.txt") || !strings.Contains(data, "parent-only") {
		t.Fatal(data)
	}
	for _, args := range []string{`{"path":"../outside"}`, `{"workspace":"other"}`, `{"base":"other"}`, `{"root":"/"}`} {
		if res, err := e.Tools().Call(ctx, run.TaskID, core.ToolCall{Tool: gitRef("git_diff"), Args: []byte(args)}); err == nil && res.State == "Succeeded" {
			t.Fatal(args)
		}
	}
	if v, err := e.GitLog(ctx, run.TaskID, 1); err != nil || len(v) != 1 {
		t.Fatal(v, err)
	}
	if v, err := e.GitBranches(ctx, run.TaskID); err != nil || len(v) != 1 {
		t.Fatal(v, err)
	}
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "edit"})
	if err != nil {
		t.Fatal(err)
	}
	turn := calls.next(t, ctx, true)
	path, err := r.WorkspaceRoot(ctx, child.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	writeGitFixture(t, path, "child-only")
	if v, err := e.GitStatus(ctx, child.TaskID); err != nil || v.State != "Succeeded" || !strings.Contains(string(v.Data), "tracked.txt") {
		t.Fatal(v, err)
	}
	if v, err := e.ChildGitDiff(ctx, child.TaskID, run.TaskID); err == nil && v.State == "Succeeded" {
		t.Fatal("reverse lookup allowed", v)
	}
	turn.answer <- core.Reply{Text: "done"}
	if _, err = e.Agents().WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	if v, err := e.ChildGitDiff(ctx, run.TaskID, child.TaskID); err != nil || v.State != "Succeeded" || !strings.Contains(string(v.Data), "child-only") || strings.Contains(string(v.Data), "parent-only") {
		t.Fatal(v, string(v.Data), err)
	}
}

func TestGitOptInAndReview(t *testing.T) {
	if _, err := Open(t.Context(), Config{GitTools: true}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
	_, r := gitFixture(t)
	calls := make(agentTestModel)
	ctx := t.Context()
	e := mustOpen(t, Config{Runner: r, Model: core.ModelFunc(calls.generate), GitTools: true, Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "ask"}, nil
	})})
	run, _ := startAgentRun(t, ctx, e, calls)
	v, err := e.GitStatus(ctx, run.TaskID)
	if err != nil || v.State != "Pending" || v.ApprovalID == "" || len(v.Data) != 0 && string(v.Data) != "null" {
		t.Fatal(v, err)
	}
	if _, err = e.GitLog(ctx, run.TaskID, 1); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
}

func TestGitSingleRoot(t *testing.T) {
	root := t.TempDir()
	r, err := local.New(local.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cfg := Config{Runner: r, Policy: core.AuthorizeFunc(permitForTest), GitTools: true}
	if e, err := Open(t.Context(), cfg); err == nil {
		e.Close()
		t.Fatal("non-Git root accepted")
	}
	fixtureGit(t, root, "init", "-q")
	calls := make(agentTestModel)
	cfg.Model = core.ModelFunc(calls.generate)
	e := mustOpen(t, cfg)
	run, _ := startAgentRun(t, t.Context(), e, calls)
	if res, err := e.GitStatus(t.Context(), run.TaskID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
}

func TestCopyIdentityFields(t *testing.T) {
	fields := childIdentityFields(Child{BaseCommit: "snapshot:abcd"})
	if fields["base_snapshot"] != "snapshot:abcd" || fields["base_commit"] != "" {
		t.Fatal(fields)
	}
}
