package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/gitstate"
)

// b0Env is the environment for the test's own Git commands: no inherited Git
// state, no global configuration and a fixed identity and clock, so the
// fixtures are byte-identical from run to run.
func b0Env() []string {
	out := make([]string, 0, 12)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(name), "GIT_") || strings.ToUpper(name) == "LC_ALL" {
			continue
		}
		out = append(out, kv)
	}
	return append(out,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Quail Test", "GIT_AUTHOR_EMAIL=quail@example.test",
		"GIT_COMMITTER_NAME=Quail Test", "GIT_COMMITTER_EMAIL=quail@example.test",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00+00:00", "GIT_COMMITTER_DATE=2026-01-01T00:00:00+00:00",
		"GIT_OPTIONAL_LOCKS=0",
	)
}

func b0RunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = b0Env()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// b0TryGit runs a command that is expected to fail, such as a conflicting merge.
func b0TryGit(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = b0Env()
	return cmd.Run()
}

func b0Write(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func b0Read(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

// b0Link creates a symlink and reports whether the platform allows it. Windows
// needs a privilege the test user may not hold, so the caller skips instead of
// failing.
func b0Link(t *testing.T, dir, target, rel string) bool {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		t.Logf("symlink %s unsupported here: %v", rel, err)
		return false
	}
	return true
}

type b0Fixture struct {
	t      *testing.T
	base   string
	root   string
	state  string
	runner *Runner
}

// b0Setup creates an empty repository and a runner over it. The state directory
// lives beside the repository, as the host requires.
func b0Setup(t *testing.T, worktrees bool) *b0Fixture {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	state := filepath.Join(base, "state")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	b0RunGit(t, root, "init", "-q", "-b", "main", ".")
	b0RunGit(t, root, "config", "core.autocrlf", "false")
	f := &b0Fixture{t: t, base: base, root: root, state: state}
	f.runner = b0RunnerOn(t, root, state, worktrees)
	return f
}

func b0RunnerOn(t *testing.T, root, state string, worktrees bool) *Runner {
	t.Helper()
	r, err := New(Config{Root: root, StateDir: state, Worktrees: worktrees, Sandbox: worktrees})
	if err != nil {
		t.Fatalf("New(%s): %v", root, err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func (f *b0Fixture) git(args ...string) string { return b0RunGit(f.t, f.root, args...) }
func (f *b0Fixture) write(rel, content string) { b0Write(f.t, f.root, rel, content) }
func (f *b0Fixture) read(rel string) string    { return b0Read(f.t, f.root, rel) }
func (f *b0Fixture) head() string              { return f.git("rev-parse", "HEAD") }

func (f *b0Fixture) commit(message string) string {
	f.git("add", "-A")
	f.git("commit", "-q", "-m", message)
	return f.head()
}

func (f *b0Fixture) status(ref core.WorkspaceRef) GitStatus {
	f.t.Helper()
	status, err := f.runner.GitStatus(context.Background(), ref)
	if err != nil {
		f.t.Fatalf("GitStatus: %v", err)
	}
	return status
}

// b0Index is the whole index as Git sees it, used to prove a query or a capture
// left the source workspace alone.
func b0Index(t *testing.T, dir string) string { return b0RunGit(t, dir, "ls-files", "-s") }

func b0File(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

// b0UnderStatus is the read-only kernel query of the source workspace: HEAD,
// the index and the working files must all be exactly as they were.
func b0SourceState(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(b0RunGit(t, root, "rev-parse", "HEAD") + "\n")
	b.WriteString(b0Index(t, root) + "\n")
	b.WriteString(b0RunGit(t, root, "status", "--porcelain") + "\n")
	b.WriteString(b0RunGit(t, root, "diff") + "\n")
	b.WriteString(b0RunGit(t, root, "diff", "--cached") + "\n")
	if data, err := os.ReadFile(filepath.Join(root, ".git", "index")); err == nil {
		sum := sha256.Sum256(data)
		b.WriteString(hex.EncodeToString(sum[:]) + "\n")
	}
	return b.String()
}

// TestGitStatusReportsBothLayers is the regression for the untrimmed porcelain
// answer: an unstaged-only change leads with a space, and the first entry of the
// list must survive it. It also covers paths with spaces and non-ASCII names.
func TestGitStatusReportsBothLayers(t *testing.T) {
	f := b0Setup(t, false)
	f.write("tracked.txt", "one\n")
	f.write("gone.txt", "two\n")
	f.commit("first commit")

	// A working-layer-only change: the porcelain line is " M tracked.txt".
	f.write("tracked.txt", "one\nworked\n")
	before := b0SourceState(t, f.root)
	status := f.status(core.WorkspaceRef{})
	if status.Head != f.head() || status.Branch != "main" || status.Detached {
		t.Fatalf("head = %+v, want main at %s", status, f.head())
	}
	if len(status.Staged) != 0 {
		t.Fatalf("staged = %+v, want none", status.Staged)
	}
	b0WantChanges(t, status.Unstaged, GitChange{Path: "tracked.txt", Status: "modified"})
	if len(status.Untracked) != 0 || status.Clean {
		t.Fatalf("status = %+v, want a dirty working layer only", status)
	}
	if b0SourceState(t, f.root) != before {
		t.Fatal("GitStatus changed the source workspace")
	}
	if diff, err := f.runner.GitDiff(context.Background(), core.WorkspaceRef{}, GitDiffOptions{}); err != nil || !strings.Contains(diff, "+worked") {
		t.Fatalf("GitDiff = %q, %v; want the unstaged edit", diff, err)
	}
}

// TestGitStatusTwoLayersAndSpecialPaths exercises the two layers at once,
// together with names that contain a space, a non-ASCII character and (where
// the platform allows it) a leading space.
func TestGitStatusTwoLayersAndSpecialPaths(t *testing.T) {
	f := b0Setup(t, false)
	f.write("tracked.txt", "base\n")
	f.write("gone.txt", "gone\n")
	f.commit("first commit")

	f.write("tracked.txt", "base\nstaged\n")
	f.git("add", "tracked.txt")
	f.write("tracked.txt", "base\nstaged\nworked\n")
	f.write("added.txt", "added\n")
	f.git("add", "added.txt")
	f.git("rm", "-q", "gone.txt")

	untracked := []string{"dir/ünïcode.txt", "sp ace.txt", "notes.md"}
	for _, rel := range untracked {
		f.write(rel, "untracked\n")
	}
	if runtime.GOOS != "windows" {
		untracked = append(untracked, " lead.txt")
		f.write(" lead.txt", "leading space\n")
	}
	sort.Strings(untracked)

	status := f.status(core.WorkspaceRef{})
	b0WantChanges(t, status.Staged,
		GitChange{Path: "added.txt", Status: "added"},
		GitChange{Path: "gone.txt", Status: "deleted"},
		GitChange{Path: "tracked.txt", Status: "modified"},
	)
	b0WantChanges(t, status.Unstaged, GitChange{Path: "tracked.txt", Status: "modified"})
	b0WantPaths(t, status.Untracked, untracked)
	if status.Clean {
		t.Fatal("a workspace with staged, unstaged and untracked paths is not clean")
	}
	if len(status.Conflicts) != 0 {
		t.Fatalf("conflicts = %v, want none", status.Conflicts)
	}

	// The managed pool and Git's own directory are never reported.
	f.write(".agents/worktrees/leak.txt", "workspace\n")
	status = f.status(core.WorkspaceRef{})
	b0WantPaths(t, status.Untracked, untracked)
}

func TestGitStatusNoCommits(t *testing.T) {
	f := b0Setup(t, false)
	f.write("first.txt", "hi\n")
	f.git("add", "first.txt")

	status := f.status(core.WorkspaceRef{})
	if status.Head != "" || status.Branch != "main" || status.Detached {
		t.Fatalf("status = %+v, want an unborn branch named main", status)
	}
	b0WantChanges(t, status.Staged, GitChange{Path: "first.txt", Status: "added"})
	if status.Clean {
		t.Fatal("a repository with a staged file is not clean")
	}
	commits, err := f.runner.GitLog(context.Background(), core.WorkspaceRef{}, 10)
	if err != nil || len(commits) != 0 {
		t.Fatalf("GitLog = %v, %v; want an empty history", commits, err)
	}
	branches, err := f.runner.GitBranches(context.Background(), core.WorkspaceRef{})
	if err != nil || len(branches) != 0 {
		t.Fatalf("GitBranches = %v, %v; want no branch yet", branches, err)
	}
	diff, err := f.runner.GitDiff(context.Background(), core.WorkspaceRef{}, GitDiffOptions{Staged: true})
	if err != nil || !strings.Contains(diff, "+hi") {
		t.Fatalf("GitDiff staged = %q, %v; want the staged content", diff, err)
	}
	// A baseline needs a commit to start from.
	if _, err := f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("CaptureBaseline on an empty repository = %v, want ErrInvalid", err)
	}
}

func TestGitDiffSides(t *testing.T) {
	f := b0Setup(t, false)
	f.write("f.txt", "a\n")
	first := f.commit("first")
	f.write("f.txt", "a\nb\n")
	f.commit("second")

	f.write("f.txt", "a\nb\nstaged\n")
	f.git("add", "f.txt")
	f.write("f.txt", "a\nb\nstaged\nworked\n")
	// An external diff driver must never be executed.
	f.git("config", "diff.external", filepath.Join(f.base, "no-such-diff-driver"))

	cases := []struct {
		name     string
		opts     GitDiffOptions
		want     []string
		wantOut  []string
		useEmpty bool
	}{
		{name: "working layer", opts: GitDiffOptions{}, want: []string{"+worked"}, wantOut: []string{"+staged"}},
		{name: "staged layer", opts: GitDiffOptions{Staged: true}, want: []string{"+staged"}, wantOut: []string{"+worked"}},
		{name: "commit base", opts: GitDiffOptions{Base: first}, want: []string{"+b", "+staged", "+worked"}},
		{name: "commit base staged", opts: GitDiffOptions{Base: first, Staged: true}, want: []string{"+b", "+staged"}, wantOut: []string{"+worked"}},
		{name: "pinned path", opts: GitDiffOptions{Paths: []string{"f.txt"}}, want: []string{"+worked"}},
		{name: "literal pattern", opts: GitDiffOptions{Paths: []string{"*.txt"}}, useEmpty: true},
		{name: "absolute path", opts: GitDiffOptions{Paths: []string{filepath.Join(f.root, "f.txt")}}, want: []string{"+worked"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			out, err := f.runner.GitDiff(context.Background(), core.WorkspaceRef{}, tt.opts)
			if err != nil {
				t.Fatalf("GitDiff(%+v): %v", tt.opts, err)
			}
			if tt.useEmpty {
				if out != "" {
					t.Fatalf("GitDiff(%+v) = %q, want no match: paths are literal, never patterns", tt.opts, out)
				}
				return
			}
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Fatalf("GitDiff(%+v) = %q, want %q", tt.opts, out, want)
				}
			}
			for _, unwanted := range tt.wantOut {
				if strings.Contains(out, unwanted) {
					t.Fatalf("GitDiff(%+v) = %q, must not contain %q", tt.opts, out, unwanted)
				}
			}
		})
	}

	for _, bad := range []string{"../escape.txt", ".git/config", ".agents/worktrees/x/y", "/etc/passwd"} {
		if _, err := f.runner.GitDiff(context.Background(), core.WorkspaceRef{}, GitDiffOptions{Paths: []string{bad}}); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("GitDiff path %q = %v, want ErrDenied", bad, err)
		}
	}
	if _, err := f.runner.GitDiff(context.Background(), core.WorkspaceRef{}, GitDiffOptions{Base: "--no-such-revision"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("GitDiff with a hostile base = %v, want ErrInvalid", err)
	}
}

func TestGitLogAndBranches(t *testing.T) {
	f := b0Setup(t, false)
	f.write("a.txt", "a\n")
	first := f.commit("first commit")
	f.write("a.txt", "a2\n")
	f.commit("second commit")
	f.write("a.txt", "a3\n")
	third := f.commit("third commit")
	f.git("branch", "feature")

	commits, err := f.runner.GitLog(context.Background(), core.WorkspaceRef{}, 2)
	if err != nil {
		t.Fatalf("GitLog: %v", err)
	}
	if len(commits) != 2 || commits[0].OID != third || commits[1].Subject != "second commit" {
		t.Fatalf("GitLog = %+v, want the two newest commits", commits)
	}
	if commits[0].Author != "Quail Test" || commits[0].Email != "quail@example.test" || commits[0].When.IsZero() {
		t.Fatalf("GitLog author = %+v, want the commit identity", commits[0])
	}
	if len(commits[0].Parents) != 1 || commits[0].Parents[0] != commits[1].OID {
		t.Fatalf("GitLog parents = %v, want the previous commit", commits[0].Parents)
	}
	all, err := f.runner.GitLog(context.Background(), core.WorkspaceRef{}, 0)
	if err != nil || len(all) != 3 || all[2].OID != first {
		t.Fatalf("GitLog(0) = %d commits, %v; want all three", len(all), err)
	}
	if _, err := f.runner.GitLog(context.Background(), core.WorkspaceRef{}, 501); !errors.Is(err, core.ErrLimit) {
		t.Fatalf("GitLog(501) = %v, want ErrLimit", err)
	}

	branches, err := f.runner.GitBranches(context.Background(), core.WorkspaceRef{})
	if err != nil {
		t.Fatalf("GitBranches: %v", err)
	}
	if len(branches) != 2 {
		t.Fatalf("GitBranches = %+v, want main and feature", branches)
	}
	current := map[string]bool{}
	for _, branch := range branches {
		if branch.Current {
			current[branch.Name] = true
		}
		if branch.OID != third {
			t.Fatalf("branch %s = %s, want %s", branch.Name, branch.OID, third)
		}
	}
	if !current["main"] || len(current) != 1 {
		t.Fatalf("current branches = %v, want main only", current)
	}

	f.git("checkout", "-q", "--detach", "HEAD")
	status := f.status(core.WorkspaceRef{})
	if !status.Detached || status.Branch != "" || status.Head != third {
		t.Fatalf("detached status = %+v, want no branch at %s", status, third)
	}
}

func TestGitQueriesRejectNonGitAndForeignRefs(t *testing.T) {
	plain := t.TempDir()
	state := t.TempDir()
	r := b0RunnerOn(t, plain, state, false)
	if _, err := r.GitStatus(context.Background(), core.WorkspaceRef{}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("GitStatus outside a repository = %v, want ErrInvalid", err)
	}
	if _, err := r.GitLog(context.Background(), core.WorkspaceRef{}, 1); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("GitLog outside a repository = %v, want ErrInvalid", err)
	}

	f := b0Setup(t, false)
	f.write("a.txt", "a\n")
	f.commit("first")
	sub := filepath.Join(f.root, "sub")
	b0Write(t, f.root, "sub/deep.txt", "deep\n")
	r2 := b0RunnerOn(t, sub, state, false)
	if _, err := r2.GitStatus(context.Background(), core.WorkspaceRef{}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("GitStatus on a subdirectory = %v, want ErrInvalid", err)
	}

	// A non-zero ref must be a verified managed workspace, which the main
	// working directory never is.
	ref := core.WorkspaceRef{ID: "b0-missing", Version: "0123456789abcdef0123456789abcdef"}
	if _, err := f.runner.GitStatus(context.Background(), ref); err == nil {
		t.Fatal("GitStatus on an unprovisioned workspace succeeded")
	}
	if _, err := f.runner.GitLog(context.Background(), ref, 1); err == nil {
		t.Fatal("GitLog on an unprovisioned workspace succeeded")
	}
	if _, err := f.runner.GitBranches(context.Background(), ref); err == nil {
		t.Fatal("GitBranches on an unprovisioned workspace succeeded")
	}
	if _, err := f.runner.GitDiff(context.Background(), ref, GitDiffOptions{}); err == nil {
		t.Fatal("GitDiff on an unprovisioned workspace succeeded")
	}
	if err := f.runner.ReplayBaseline(context.Background(), ref, strings.Repeat("0", 32)); err == nil {
		t.Fatal("ReplayBaseline into an unprovisioned workspace succeeded")
	}
}

// TestCaptureBaselineIsReadOnly proves that a capture never touches the source
// workspace, and that the record it writes can be inspected afterwards.
func TestCaptureBaselineIsReadOnly(t *testing.T) {
	f := b0Setup(t, false)
	f.write("tracked.txt", "base\n")
	f.write("bin.dat", "\x00\x01base\x00")
	f.commit("first commit")

	f.write("tracked.txt", "base\nstaged\n")
	f.git("add", "tracked.txt")
	f.write("tracked.txt", "base\nstaged\nworked\n")
	f.write("bin.dat", "\x00\x01worked\xff\x00")
	f.write("notes.md", "notes\n")
	f.write("node_modules/pkg/index.js", "ignored cache\n")

	before := b0SourceState(t, f.root)
	head := f.head()
	baseline, err := f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{IncludeUntracked: true})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	if b0SourceState(t, f.root) != before {
		t.Fatal("CaptureBaseline changed the source workspace")
	}
	if len(baseline.ID) != 32 {
		t.Fatalf("baseline ID = %q, want a 32 character identifier", baseline.ID)
	}
	if baseline.BaseCommit != head || baseline.SourceHead != head {
		t.Fatalf("baseline base = %s / %s, want the source HEAD %s", baseline.BaseCommit, baseline.SourceHead, head)
	}
	b0WantChanges(t, baseline.Staged, GitChange{Path: "tracked.txt", Status: "modified"})
	b0WantChanges(t, baseline.Unstaged,
		GitChange{Path: "bin.dat", Status: "modified"},
		GitChange{Path: "tracked.txt", Status: "modified"},
	)
	b0WantPaths(t, baseline.Untracked, []string{"notes.md"})
	b0WantPaths(t, baseline.Excluded, []string{"node_modules/pkg/index.js"})
	if baseline.Digest == "" {
		t.Fatal("the baseline carries no digest")
	}
	manifest := filepath.Join(f.state, "baselines", baseline.ID, "baseline.json")
	if _, err := os.Stat(manifest); err != nil {
		t.Fatalf("the baseline was not persisted: %v", err)
	}
}

// TestCaptureBaselineFiltersUntracked covers the default exclusions: secrets are
// never inherited, caches and junk only when left unauthorized, and the managed
// pool is never even reported.
func TestCaptureBaselineFiltersUntracked(t *testing.T) {
	f := b0Setup(t, false)
	f.write("tracked.txt", "base\n")
	f.commit("first commit")
	f.write("notes.md", "notes\n")
	f.write(".env", "SECRET=1\n")
	f.write(".env.example", "SECRET=\n")
	f.write("node_modules/pkg/index.js", "cache\n")
	f.write(".DS_Store", "junk\n")
	f.write(".agents/worktrees/leak.txt", "workspace\n")

	// Default: everything untracked that passes the rules.
	baseline, err := f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{IncludeUntracked: true})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	b0WantPaths(t, baseline.Untracked, []string{".env.example", "notes.md"})
	b0WantPaths(t, baseline.Excluded, []string{".DS_Store", ".env", "node_modules/pkg/index.js"})

	// An explicit authorization overrides the cache rule but never a secret.
	baseline, err = f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{
		IncludeUntracked: true,
		Paths:            []string{"node_modules", "notes.md", ".env"},
	})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	b0WantPaths(t, baseline.Untracked, []string{"node_modules/pkg/index.js", "notes.md"})
	b0WantPaths(t, baseline.Excluded, []string{".DS_Store", ".env", ".env.example"})

	// Without the flag nothing untracked is captured, whatever Paths says.
	baseline, err = f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{
		IncludeUntracked: false,
		Paths:            []string{"notes.md"},
	})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	if len(baseline.Untracked) != 0 {
		t.Fatalf("untracked = %v, want none", baseline.Untracked)
	}
	b0WantPaths(t, baseline.Excluded, []string{".DS_Store", ".env", ".env.example", "node_modules/pkg/index.js", "notes.md"})
}

func TestCaptureBaselineRefusesConflictsAndWrongBase(t *testing.T) {
	f := b0Setup(t, false)
	f.write("shared.txt", "one\n")
	base := f.commit("first commit")

	f.git("checkout", "-q", "-b", "other")
	f.write("shared.txt", "two\n")
	f.commit("other side")
	f.git("checkout", "-q", "main")
	f.write("shared.txt", "three\n")
	f.commit("main side")
	if err := b0TryGit(f.root, "merge", "other"); err == nil {
		// A clean merge would not leave a conflict to refuse.
		t.Skip("the merge did not conflict")
	}

	status := f.status(core.WorkspaceRef{})
	if len(status.Conflicts) == 0 {
		t.Fatalf("conflicts = %v, want the unmerged path", status.Conflicts)
	}
	if _, err := f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("CaptureBaseline with a conflict = %v, want ErrConflict", err)
	}

	// Resolve, then ask for a baseline on a commit the changes were not made on.
	f.git("checkout", "--theirs", "shared.txt")
	f.git("add", "shared.txt")
	f.write("extra.txt", "changed\n")
	f.git("add", "extra.txt")
	if _, err := f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, base, BaselineOptions{}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("CaptureBaseline on a foreign base = %v, want ErrConflict", err)
	}
	if _, err := f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "no-such-rev", BaselineOptions{}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("CaptureBaseline on an unknown base = %v, want ErrInvalid", err)
	}
}

func TestCaptureBaselineNeedsStateDirectory(t *testing.T) {
	f := b0Setup(t, false)
	f.write("a.txt", "a\n")
	f.commit("first")
	f.write("a.txt", "b\n")

	plain, err := New(Config{Root: f.root})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer plain.Close()
	if _, err := plain.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("CaptureBaseline without a state directory = %v, want ErrUnsupported", err)
	}
	// A state directory inside the repository is refused before anything else.
	f.runner.cfg.StateDir = filepath.Join(f.root, ".state")
	if _, err := f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("CaptureBaseline with the state directory in the repository = %v, want ErrDenied", err)
	}
}

// TestReplayBaselineIntoTwoSiblings is the B0 contract: one capture, two
// independent workspaces, both rebuilt to exactly the source's uncommitted
// state, and the source left untouched.
func TestReplayBaselineIntoTwoSiblings(t *testing.T) {
	f := b0Setup(t, true)
	f.write("tracked.txt", "base\n")
	f.write("gone.txt", "gone\n")
	f.write("workonly.txt", "base\n")
	f.write("bin.dat", "\x00\x01base\x00")
	base := f.commit("first commit")

	// Both layers, a staged addition, a staged deletion, a binary change and an
	// untracked file that must be authorized explicitly.
	f.write("tracked.txt", "base\nstaged\n")
	f.git("add", "tracked.txt")
	f.write("tracked.txt", "base\nstaged\nworked\n")
	f.git("rm", "-q", "gone.txt")
	f.write("added.txt", "added\n")
	f.git("add", "added.txt")
	f.write("workonly.txt", "base\nworked\n")
	f.write("bin.dat", "\x00\x01worked\xff\x00")
	f.write("notes.md", "notes\n")
	f.write(".env", "SECRET=1\n")

	sourceStatus := f.status(core.WorkspaceRef{})
	before := b0SourceState(t, f.root)
	baseline, err := f.runner.CaptureBaseline(context.Background(), core.WorkspaceRef{}, "", BaselineOptions{IncludeUntracked: true})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	if baseline.BaseCommit != base {
		t.Fatalf("base = %s, want %s", baseline.BaseCommit, base)
	}
	// The source does have the secret untracked; the baseline records it as
	// excluded and never stores its bytes.
	b0WantPaths(t, sourceStatus.Untracked, []string{".env", "notes.md"})
	b0WantPaths(t, baseline.Untracked, []string{"notes.md"})
	b0WantPaths(t, baseline.Excluded, []string{".env"})
	b0NoSecretStored(t, f.state, baseline.ID, "SECRET=1")

	ctx := context.Background()
	targets := make([]core.WorkspaceRef, 0, 2)
	for _, id := range []string{"b0-first", "b0-second"} {
		ref, err := f.runner.CreateWorkspace(ctx, id, base)
		if err != nil {
			t.Fatalf("CreateWorkspace(%s): %v", id, err)
		}
		targets = append(targets, ref)
	}
	for _, ref := range targets {
		if err := f.runner.ReplayBaseline(ctx, ref, baseline.ID); err != nil {
			t.Fatalf("ReplayBaseline(%s): %v", ref.ID, err)
		}
		root, err := f.runner.WorkspaceRoot(ctx, ref)
		if err != nil {
			t.Fatalf("WorkspaceRoot(%s): %v", ref.ID, err)
		}
		got := f.status(ref)
		b0WantChanges(t, got.Staged, sourceStatus.Staged...)
		b0WantChanges(t, got.Unstaged, sourceStatus.Unstaged...)
		// The tracked layers are inherited whole; the untracked list is the
		// captured selection, which left the secret out.
		b0WantPaths(t, got.Untracked, baseline.Untracked)
		if got.Head != base {
			t.Fatalf("%s HEAD = %s, want %s", ref.ID, got.Head, base)
		}
		// The working files, the staged content and the deletions all match.
		b0WantFile(t, root, "tracked.txt", "base\nstaged\nworked\n")
		b0WantFile(t, root, "workonly.txt", "base\nworked\n")
		b0WantFile(t, root, "bin.dat", "\x00\x01worked\xff\x00")
		b0WantFile(t, root, "added.txt", "added\n")
		b0WantFile(t, root, "notes.md", "notes\n")
		if _, err := os.Stat(filepath.Join(root, "gone.txt")); !os.IsNotExist(err) {
			t.Fatalf("%s still holds the deleted file (%v)", ref.ID, err)
		}
		if _, err := os.Stat(filepath.Join(root, ".env")); !os.IsNotExist(err) {
			t.Fatalf("%s inherited a secret (%v)", ref.ID, err)
		}
		if staged := b0RunGit(t, root, "show", ":tracked.txt"); staged != "base\nstaged" {
			t.Fatalf("%s staged content = %q, want the source's staged bytes", ref.ID, staged)
		}

		// Replaying again is refused: the workspace now carries the baseline,
		// and a replay never overwrites work that is already there.
		if err := f.runner.ReplayBaseline(ctx, ref, baseline.ID); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("second ReplayBaseline(%s) = %v, want ErrConflict", ref.ID, err)
		}
	}
	// The source workspace is still exactly as it was, and its own HEAD, index
	// and working files were never touched by the replays.
	if b0SourceState(t, f.root) != before {
		t.Fatal("ReplayBaseline changed the source workspace")
	}

	// The main working directory is never a replay target.
	if err := f.runner.ReplayBaseline(ctx, core.WorkspaceRef{}, baseline.ID); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("ReplayBaseline into the main directory = %v, want ErrDenied", err)
	}
	// An unknown identifier names no baseline at all.
	if err := f.runner.ReplayBaseline(ctx, targets[0], strings.Repeat("ab", 16)); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("ReplayBaseline with an unknown id = %v, want ErrInvalid", err)
	}
	if err := f.runner.ReplayBaseline(ctx, targets[0], "../escape"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("ReplayBaseline with a traversal id = %v, want ErrInvalid", err)
	}
}

// TestReplayBaselineRefusesUnsafeTargets covers the conservative refusals: a
// workspace on another commit, a workspace with its own edits, an ignored file
// in the way, a damaged record and a checkout living inside the state
// directory.
func TestReplayBaselineRefusesUnsafeTargets(t *testing.T) {
	f := b0Setup(t, true)
	f.write("tracked.txt", "base\n")
	older := f.commit("first commit")
	f.write("tracked.txt", "second\n")
	f.commit("second commit")
	f.write("tracked.txt", "second\nedited\n")
	f.write("notes.md", "notes\n")

	ctx := context.Background()
	baseline, err := f.runner.CaptureBaseline(ctx, core.WorkspaceRef{}, "", BaselineOptions{IncludeUntracked: true})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}

	// A workspace on a different commit than the baseline's base.
	stale, err := f.runner.CreateWorkspace(ctx, "b0-stale", older)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if err := f.runner.ReplayBaseline(ctx, stale, baseline.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("ReplayBaseline on another commit = %v, want ErrConflict", err)
	}

	// A workspace that already has its own edit.
	dirty, err := f.runner.CreateWorkspace(ctx, "b0-dirty", baseline.BaseCommit)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	root, err := f.runner.WorkspaceRoot(ctx, dirty)
	if err != nil {
		t.Fatalf("WorkspaceRoot: %v", err)
	}
	b0Write(t, root, "tracked.txt", "the user's own edit\n")
	if err := f.runner.ReplayBaseline(ctx, dirty, baseline.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("ReplayBaseline over local work = %v, want ErrConflict", err)
	}
	if got := b0File(t, root, "tracked.txt"); got != "the user's own edit\n" {
		t.Fatalf("the user's edit was overwritten: %q", got)
	}

	// An ignored file with the name a baseline would create: the status query
	// stays clean, and the replay must still refuse instead of overwriting it.
	ignored, err := f.runner.CreateWorkspace(ctx, "b0-ignored", baseline.BaseCommit)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	ignoredRoot, err := f.runner.WorkspaceRoot(ctx, ignored)
	if err != nil {
		t.Fatalf("WorkspaceRoot: %v", err)
	}
	b0Write(t, ignoredRoot, "notes.md", "the user's ignored notes\n")
	exclude := filepath.Join(f.root, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, []byte("notes.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status := f.status(ignored); !status.Clean {
		t.Fatalf("the target with an ignored file should look clean: %+v", status)
	}
	if err := f.runner.ReplayBaseline(ctx, ignored, baseline.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("ReplayBaseline over an ignored file = %v, want ErrConflict", err)
	}
	if got := b0File(t, ignoredRoot, "notes.md"); got != "the user's ignored notes\n" {
		t.Fatalf("the ignored file was overwritten: %q", got)
	}

	// A damaged record: the stored content is missing.
	damaged, err := f.runner.CreateWorkspace(ctx, "b0-damaged", baseline.BaseCommit)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	objects := filepath.Join(f.state, "baselines", baseline.ID, "objects")
	entries, err := os.ReadDir(objects)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no stored objects: %v", err)
	}
	if err := os.Remove(filepath.Join(objects, entries[0].Name())); err != nil {
		t.Fatal(err)
	}
	if err := f.runner.ReplayBaseline(ctx, damaged, baseline.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("ReplayBaseline with missing content = %v, want ErrConflict", err)
	}

	// A checkout living inside the state directory is refused outright.
	nested := filepath.Join(f.state, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	b0RunGit(t, nested, "init", "-q", "-b", "main", ".")
	if err := gitstate.Replay(ctx, nested, baseline.ID, f.state); err == nil {
		t.Fatal("Replay into a checkout inside the state directory succeeded")
	}
}

// TestReplayBaselineRefusesHostileManifest proves that a hand-edited record is
// refused before anything is written: a path escaping the workspace never
// reaches the disk.
func TestReplayBaselineRefusesHostileManifest(t *testing.T) {
	f := b0Setup(t, true)
	f.write("tracked.txt", "base\n")
	base := f.commit("first commit")
	f.write("tracked.txt", "base\nedited\n")
	ctx := context.Background()
	baseline, err := f.runner.CaptureBaseline(ctx, core.WorkspaceRef{}, "", BaselineOptions{})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	target, err := f.runner.CreateWorkspace(ctx, "b0-hostile", base)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	root, err := f.runner.WorkspaceRoot(ctx, target)
	if err != nil {
		t.Fatalf("WorkspaceRoot: %v", err)
	}

	// Rewrite the manifest with an escaping path and a matching digest, so only
	// the manifest verification can refuse it.
	manifestPath := filepath.Join(f.state, "baselines", baseline.ID, "baseline.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest gitstate.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	escape := "../escaped.txt"
	for i := range manifest.Entries {
		if manifest.Entries[i].Layer == "worktree" {
			manifest.Entries[i].Path = escape
		}
	}
	for i := range manifest.Unstaged {
		manifest.Unstaged[i].Path = escape
	}
	manifest.Digest = ""
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	manifest.Digest = hex.EncodeToString(sum[:])
	if body, err = json.Marshal(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, body, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := f.runner.ReplayBaseline(ctx, target, baseline.ID); !errors.Is(err, core.ErrDenied) && !errors.Is(err, core.ErrConflict) {
		t.Fatalf("ReplayBaseline with an escaping path = %v, want ErrDenied or ErrConflict", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("a file was written outside the workspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.root, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("a file was written into the source workspace: %v", err)
	}
}

// TestReplayBaselineLinks covers a tracked link whose target changed in the
// working layer, and the refusal of an untracked link leaving the workspace.
func TestReplayBaselineLinks(t *testing.T) {
	f := b0Setup(t, true)
	f.write("first.txt", "first\n")
	f.write("second.txt", "second\n")
	if !b0Link(t, f.root, "first.txt", "link.txt") {
		t.Skip("this platform does not allow the test to create symlinks")
	}
	base := f.commit("first commit")
	// The tracked link now points at another file inside the workspace.
	if err := os.Remove(filepath.Join(f.root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if !b0Link(t, f.root, "second.txt", "link.txt") {
		t.Skip("this platform does not allow the test to create symlinks")
	}
	ctx := context.Background()
	baseline, err := f.runner.CaptureBaseline(ctx, core.WorkspaceRef{}, "", BaselineOptions{})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	target, err := f.runner.CreateWorkspace(ctx, "b0-link", base)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if err := f.runner.ReplayBaseline(ctx, target, baseline.ID); err != nil {
		t.Fatalf("ReplayBaseline: %v", err)
	}
	root, err := f.runner.WorkspaceRoot(ctx, target)
	if err != nil {
		t.Fatalf("WorkspaceRoot: %v", err)
	}
	got, err := os.Readlink(filepath.Join(root, "link.txt"))
	if err != nil || got != "second.txt" {
		t.Fatalf("link target = %q, %v; want second.txt", got, err)
	}

	// An untracked link that leaves the workspace is refused, not inherited.
	if !b0Link(t, f.root, "../escape", "outside.txt") {
		t.Skip("this platform does not allow the test to create symlinks")
	}
	if _, err := f.runner.CaptureBaseline(ctx, core.WorkspaceRef{}, "", BaselineOptions{IncludeUntracked: true}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("CaptureBaseline with an escaping link = %v, want ErrDenied", err)
	}
}

func TestGitStatusMatchesGitForCleanWorkspace(t *testing.T) {
	f := b0Setup(t, false)
	f.write("a.txt", "a\n")
	f.commit("first commit")
	status := f.status(core.WorkspaceRef{})
	if !status.Clean || len(status.Staged) != 0 || len(status.Unstaged) != 0 || len(status.Untracked) != 0 {
		t.Fatalf("status = %+v, want a clean workspace", status)
	}
	want, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if status.Root != want {
		t.Fatalf("root = %s, want %s", status.Root, want)
	}
}

func b0WantChanges(t *testing.T, got []GitChange, want ...GitChange) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("changes = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("change %d = %+v, want %+v (all: %+v)", i, got[i], want[i], got)
		}
	}
}

func b0WantPaths(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("path %d = %q, want %q (all: %v)", i, got[i], want[i], got)
		}
	}
}

func b0WantFile(t *testing.T, dir, rel, want string) {
	t.Helper()
	if got := b0File(t, dir, rel); got != want {
		t.Fatalf("%s = %q, want %q", rel, got, want)
	}
}

// b0NoSecretStored proves that the bytes of an excluded file are nowhere in the
// persisted baseline: not in the manifest and not in any stored object. The
// manifest still names the path in its excluded list, which is what a reviewer
// needs to see; the content itself must never be copied.
func b0NoSecretStored(t *testing.T, state, id, secret string) {
	t.Helper()
	root := filepath.Join(state, "baselines", id)
	err := filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := os.ReadFile(name)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(data), secret) {
			t.Fatalf("%s holds the excluded content", name)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the baseline: %v", err)
	}
}
