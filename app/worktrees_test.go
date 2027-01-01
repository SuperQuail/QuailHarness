package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "core.hooksPath=" + filepath.Join(dir, "no-hooks"), "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(entry), "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func localDelegation(t *testing.T, root string, policy core.Authorizer) (context.Context, *Engine, agentTestModel) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	runner, err := local.New(local.Config{Root: root, Worktrees: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runner.Close() })
	calls := make(agentTestModel)
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Mode: core.WorkspaceWrite,
		Toolset: toolset.Coding().With(toolset.Delegation, toolset.Jobs), Runner: runner, Policy: policy, MaxParallel: 2})
	return ctx, e, calls
}

func TestWorktreeParallelWriters(t *testing.T) {
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	fixtureGit(t, root, "commit", "-q", "--allow-empty", "-m", "base")
	base := fixtureGit(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "result"), []byte("user"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", "result")
	if err := os.WriteFile(filepath.Join(root, "result"), []byte("dirty"), 0600); err != nil {
		t.Fatal(err)
	}
	authorized := make(chan core.ToolContext, 8)
	ctx, e, calls := localDelegation(t, root, core.AuthorizeFunc(func(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name == "write_file" {
			authorized <- tc
		}
		return permitForTest(ctx, tc)
	}))
	run, parent := startAgentRun(t, ctx, e, calls)
	spawn := func(task string) (Child, error) {
		return e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: task}, Key("spawn/"+task))
	}
	for _, def := range parent.req.Tools {
		if def.Ref.Name == "exec_command" || strings.HasPrefix(def.Ref.Name, "job_") {
			t.Fatal("parent received a disabled tool", def.Ref.Name)
		}
	}
	type response struct {
		child Child
		err   error
	}
	retries := make(chan response, 4)
	for range cap(retries) {
		go func() {
			child, err := spawn("one")
			retries <- response{child, err}
		}()
	}
	var a Child
	for range cap(retries) {
		result := <-retries
		if result.err != nil || a.ID != "" && result.child != a {
			t.Fatalf("concurrent replay: %+v %v", result.child, result.err)
		}
		a = result.child
	}
	one := calls.next(t, ctx, true)
	var command bool
	for _, def := range one.req.Tools {
		if def.Ref.Name == "exec_command" {
			command = true
			if strings.Contains(string(def.Schema), "sandbox_permissions") {
				t.Fatal("worktree offered escalation")
			}
		}
	}
	if !command {
		t.Fatal("child missing workspace command")
	}
	// Move the parent's HEAD between spawns. Both writers must use the first
	// committed base, even though the parent now tracks the same path.
	fixtureGit(t, root, "commit", "-q", "-m", "parent moved")
	b, err := spawn("two")
	if err != nil {
		t.Fatal(err)
	}
	two := calls.next(t, ctx, true)
	if _, err := spawn("over-limit"); !errors.Is(err, core.ErrLimit) {
		t.Fatal("worktree allocation exceeded MaxParallel", err)
	}
	if a.Workspace.ID == "" || b.Workspace.ID == "" || a.Workspace.ID == b.Workspace.ID || a.BaseCommit != base || b.BaseCommit != base {
		t.Fatalf("unexpected bindings: %+v %+v", a, b)
	}
	// Both model calls are live before either writer gets its answer.
	one.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("a", "write_file", `{"path":"result","content":"one"}`)}}
	two.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("b", "write_file", `{"path":"result","content":"two"}`)}}
	for range 2 {
		turn := calls.next(t, ctx, true)
		turn.answer <- core.Reply{Text: "wrote result"}
	}
	results, err := e.Agents().WaitAll(ctx, []string{a.ID, b.ID})
	if err != nil || len(results) != 2 {
		t.Fatal(results, err)
	}
	seen := map[core.WorkspaceRef]string{}
	close(authorized)
	for tc := range authorized {
		seen[tc.Workspace] = tc.Root
	}
	for child, want := range map[Child]string{a: "one", b: "two"} {
		path := filepath.Join(root, ".agents", "worktrees", child.Workspace.ID)
		data, err := os.ReadFile(filepath.Join(path, "result"))
		if err != nil || string(data) != want || seen[child.Workspace] != path {
			t.Fatalf("child %s: %q %v policy=%v", want, data, err, seen)
		}
		if branch := fixtureGit(t, path, "branch", "--show-current"); branch != "qh/"+child.Workspace.ID {
			t.Fatal(branch)
		}
		lease, err := e.Lease(ctx, child.TaskID)
		if err != nil || lease.RevokedAt == nil || lease.ResourceRef != child.Workspace.ID || lease.ResourceVersion != child.Workspace.Version {
			t.Fatal(lease, err)
		}
		result, err := e.Agents().Result(ctx, child.ID)
		if err != nil || result.Workspace != child.Workspace || result.BaseCommit != base || result.State != "Succeeded" {
			t.Fatal(result, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "result")); err != nil || string(data) != "dirty" || fixtureGit(t, root, "show", ":result") != "user" {
		t.Fatal("changed parent worktree or index", string(data), err)
	}
	if got := strings.Count(fixtureGit(t, root, "worktree", "list", "--porcelain"), "worktree "); got != 3 {
		t.Fatalf("expected exactly one checkout per unique request, got %d", got)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "wrote result", "Succeeded")
}

func TestWorktreeReadOnlyAndFailClosed(t *testing.T) {
	root := t.TempDir()
	ctx, e, calls := localDelegation(t, root, core.AuthorizeFunc(permitForTest))
	run, parent := startAgentRun(t, ctx, e, calls)
	var spawn core.ToolDef
	for _, def := range parent.req.Tools {
		if def.Ref.Name == "agent_spawn" {
			spawn = def
		}
	}
	if !strings.Contains(string(spawn.Schema), "isolated") {
		t.Fatal("model did not receive the isolation option")
	}
	call := resourceCall("agent_spawn", map[string]any{"task": "inspect", "isolation": "read_only"})
	result, err := e.Tools().Call(ctx, run.TaskID, call)
	if err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	reader := calls.next(t, ctx, true)
	for _, def := range reader.req.Tools {
		if WriteTool(def.Ref.Name) {
			t.Fatalf("read-only child can write via %s", def.Ref.Name)
		}
	}
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "write"}); err == nil {
		t.Fatal("checkout failure silently admitted a writer in a non-repository")
	}
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "write", Isolation: "shared"}); !errors.Is(err, core.ErrDenied) {
		t.Fatal("writable shared task bypassed isolation", err)
	}
	children, err := e.Agents().List(ctx, run.TaskID)
	if err != nil || len(children) != 1 || children[0].Workspace.ID != "" {
		t.Fatal(children, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".agents")); !os.IsNotExist(err) {
		t.Fatal("unexpected workspace pool", err)
	}
	reader.answer <- core.Reply{Text: "inspection complete"}
	finishAgentRun(t, ctx, e, calls, run, parent, "inspection complete", "Succeeded")
}

func TestWorktreeModelSpawnAndApproval(t *testing.T) {
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	fixtureGit(t, root, "commit", "-q", "--allow-empty", "-m", "base")
	ctx, e, calls := localDelegation(t, root, core.AuthorizeFunc(askForWriteForTest))
	run, parent := startAgentRun(t, ctx, e, calls)
	parent.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("spawn", "agent_spawn", `{"task":"edit","isolation":"isolated"}`)}}
	var writer, next agentTestCall
	for range 2 {
		select {
		case c := <-calls:
			if isChildRequest(c.req) {
				writer = c
			} else {
				next = c
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	children, err := e.Agents().List(ctx, run.TaskID)
	if err != nil || len(children) != 1 || children[0].Workspace.ID == "" || writer.answer == nil || next.answer == nil {
		t.Fatal(children, err)
	}
	child := children[0]
	if !strings.Contains(string(raw(next.req.Messages)), child.Workspace.ID) {
		t.Fatal("model did not receive its child workspace")
	}
	pending, err := e.Tools().Call(ctx, child.TaskID, writeForEffectTest())
	if err != nil || pending.State != "Pending" {
		t.Fatal(pending, err)
	}
	ap, err := e.Approvals().Get(ctx, pending.ApprovalID)
	path := filepath.Join(root, ".agents", "worktrees", child.Workspace.ID)
	if err != nil || ap.Root != path || ap.TaskID != child.TaskID || ap.Applicant != child.ID {
		t.Fatal(ap, err)
	}
	if _, err := os.Stat(filepath.Join(path, "test")); !os.IsNotExist(err) {
		t.Fatal("write before grant", err)
	}
	if _, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(ap.Version)); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(path, "test")); err != nil || string(data) != "ok" {
		t.Fatal("missing approved change", string(data), err)
	}
	if _, err := os.Stat(filepath.Join(root, "test")); !os.IsNotExist(err) {
		t.Fatal("approved change leaked into the parent", err)
	}
	writer.answer <- core.Reply{Text: "approved edit"}
	finishAgentRun(t, ctx, e, calls, run, next, "approved edit", "Succeeded")
}

func TestWorktreePlannedDelegations(t *testing.T) {
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	fixtureGit(t, root, "commit", "-q", "--allow-empty", "-m", "base")
	ctx, e, calls := localDelegation(t, root, core.AuthorizeFunc(permitForTest))
	s := mustCreate(t, e, SessionConfig{Delegates: []Delegate{
		{Name: "developer", When: "Independent implementation"},
		{Name: "lead", When: "Cross-cutting implementation"},
	}})
	run, err := s.Send(ctx, "implement", DelegateTo("developer", "write a"), DelegateTo("lead", "write b"))
	if err != nil {
		t.Fatal(err)
	}
	first, second := calls.next(t, ctx, true), calls.next(t, ctx, true)
	children, err := e.Agents().List(ctx, run.TaskID)
	if err != nil || len(children) != 2 || !strings.HasPrefix(children[0].Workspace.ID, "developer-") || !strings.HasPrefix(children[1].Workspace.ID, "lead-") || children[0].BaseCommit != children[1].BaseCommit || children[0].BaseCommit == "" {
		t.Fatal(children, err)
	}
	first.answer <- core.Reply{Text: "first report"}
	second.answer <- core.Reply{Text: "second report"}
	parent := calls.next(t, ctx, false)
	for _, child := range children {
		if !strings.Contains(string(raw(parent.req.Messages)), child.Workspace.ID) {
			t.Fatal("missing worktree in summary", child.ID)
		}
	}
	parent.answer <- core.Reply{Text: "summary"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}
