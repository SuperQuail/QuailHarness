package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// testEnv is the environment for the test's own Git commands: no inherited Git
// state, no global configuration and an explicit author identity.
func testEnv() []string {
	out := make([]string, 0, 8)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if inheritedGitVar(name) {
			continue
		}
		out = append(out, kv)
	}
	return append(out,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Quail Test",
		"GIT_AUTHOR_EMAIL=quail@example.test",
		"GIT_COMMITTER_NAME=Quail Test",
		"GIT_COMMITTER_EMAIL=quail@example.test",
	)
}

func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = testEnv()
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runGit(dir, args...)
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return out
}

// checkout is a throwaway Git repository created for one test.
type checkout struct {
	t    *testing.T
	root string
	base string
}

func newCheckout(t *testing.T) *checkout {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &checkout{t: t, root: dir}
	gitCmd(t, dir, "init", "--quiet", "-b", "main", ".")
	// The author is repository-local so the commands this package runs, which
	// ignore global configuration, still find an identity.
	gitCmd(t, dir, "config", "user.name", "Quail Test")
	gitCmd(t, dir, "config", "user.email", "quail@example.test")
	gitCmd(t, dir, "config", "commit.gpgsign", "false")
	c.commit("tracked.txt", "base\n", "base")
	c.base = gitCmd(t, dir, "rev-parse", "HEAD")
	return c
}

func (c *checkout) commit(name, content, message string) string {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.root, name), []byte(content), 0o600); err != nil {
		c.t.Fatal(err)
	}
	gitCmd(c.t, c.root, "add", name)
	gitCmd(c.t, c.root, "commit", "--quiet", "-m", message)
	return gitCmd(c.t, c.root, "rev-parse", "HEAD")
}

func (c *checkout) workspace(id string) string {
	return filepath.Join(c.root, ".agents", "worktrees", id)
}

func (c *checkout) record(id string) string {
	return filepath.Join(c.root, ".git", recordDirName, id+".json")
}

// provision creates a workspace and verifies it resolves.
func (c *checkout) provision(id string) (core.WorkspaceRef, string) {
	c.t.Helper()
	ref, err := Create(c.t.Context(), c.root, id, c.base)
	if err != nil {
		c.t.Fatalf("Create(%q): %v", id, err)
	}
	path, err := Resolve(c.t.Context(), c.root, ref)
	if err != nil {
		c.t.Fatalf("Resolve(%q): %v", id, err)
	}
	if path != c.workspace(id) {
		c.t.Fatalf("Resolve(%q) = %s, want %s", id, path, c.workspace(id))
	}
	return ref, path
}

func TestBasePinsHead(t *testing.T) {
	c := newCheckout(t)
	got, err := Base(t.Context(), c.root)
	if err != nil || got != c.base {
		t.Fatalf("Base = %q, %v; want %q", got, err, c.base)
	}
	if !oidPattern.MatchString(got) {
		t.Fatalf("Base returned %q, not a full commit OID", got)
	}
	if _, err := os.Lstat(filepath.Join(c.root, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("Base created a workspace pool: %v", err)
	}
	// A move of HEAD is reported, and a detached HEAD still pins one commit.
	next := c.commit("tracked.txt", "second\n", "second")
	if got, err := Base(t.Context(), c.root); err != nil || got != next || got == c.base {
		t.Fatalf("Base after commit = %q, %v; want %q", got, err, next)
	}
	gitCmd(t, c.root, "checkout", "--quiet", "--detach", next)
	if got, err := Base(t.Context(), c.root); err != nil || got != next {
		t.Fatalf("Base on detached HEAD = %q, %v; want %q", got, err, next)
	}
	// Anything that is not the root of a checkout is refused.
	if _, err := Base(t.Context(), t.TempDir()); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("Base on a plain directory: %v", err)
	}
	nested := filepath.Join(c.root, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Base(t.Context(), nested); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("Base on a subdirectory: %v", err)
	}
	if _, err := Base(t.Context(), ""); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("Base on an empty root: %v", err)
	}
}

func TestCreateProvisionsWorkspace(t *testing.T) {
	c := newCheckout(t)
	ref, err := Create(t.Context(), c.root, "alpha-1", c.base)
	if err != nil {
		t.Fatal(err)
	}
	if ref.ID != "alpha-1" || ref.NodeID != "" || !versionPattern.MatchString(ref.Version) {
		t.Fatalf("Create returned %+v", ref)
	}
	path := c.workspace("alpha-1")
	dir, err := Resolve(t.Context(), c.root, ref)
	if err != nil {
		t.Fatal(err)
	}
	if dir != path || !filepath.IsAbs(dir) {
		t.Fatalf("Resolve = %q, want the absolute directory %q", dir, path)
	}
	// The workspace is a real checkout of the frozen baseline, on its own branch.
	if got := gitCmd(t, path, "rev-parse", "HEAD"); got != c.base {
		t.Fatalf("workspace HEAD = %s, want %s", got, c.base)
	}
	if got := gitCmd(t, path, "symbolic-ref", "HEAD"); got != "refs/heads/qh/alpha-1" {
		t.Fatalf("workspace branch = %s", got)
	}
	if got := gitCmd(t, c.root, "rev-parse", "--verify", "refs/heads/qh/alpha-1"); got != c.base {
		t.Fatalf("source branch = %s, want %s", got, c.base)
	}
	content, err := os.ReadFile(filepath.Join(path, "tracked.txt"))
	if err != nil || string(content) != "base\n" {
		t.Fatalf("workspace content = %q, %v", content, err)
	}
	// The pool keeps itself out of the source checkout.
	ignore, err := os.ReadFile(filepath.Join(c.root, ".agents", "worktrees", ".gitignore"))
	if err != nil || string(ignore) != "*\n" {
		t.Fatalf("pool ignore = %q, %v", ignore, err)
	}
	// The trusted record pins the identity, the baseline and the directory.
	data, err := os.ReadFile(c.record("alpha-1"))
	if err != nil {
		t.Fatal(err)
	}
	var rec record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ID != "alpha-1" || rec.Version != ref.Version || rec.Base != c.base || rec.Path != path || rec.Branch != "qh/alpha-1" || rec.Admin == "" {
		t.Fatalf("record = %+v", rec)
	}
	// Each provisioning gets its own generation.
	other, err := Create(t.Context(), c.root, "beta", c.base)
	if err != nil {
		t.Fatal(err)
	}
	if other.Version == ref.Version {
		t.Fatal("two workspaces shared one generation token")
	}
}

func TestCreateAcceptsSafeNames(t *testing.T) {
	c := newCheckout(t)
	long := "a" + strings.Repeat("b", 63)
	if len(long) != 64 {
		t.Fatalf("bad fixture length %d", len(long))
	}
	for _, id := range []string{"a", "a1", "a-1", "alpha-1-beta", "x9-", long} {
		ref, err := Create(t.Context(), c.root, id, c.base)
		if err != nil {
			t.Fatalf("Create(%q): %v", id, err)
		}
		if path, err := Resolve(t.Context(), c.root, ref); err != nil || path != c.workspace(id) {
			t.Fatalf("Resolve(%q) = %q, %v", id, path, err)
		}
	}
}

func TestCreateRejectsUnsafeRequests(t *testing.T) {
	c := newCheckout(t)
	other := newCheckout(t)
	foreign := other.commit("foreign.txt", "foreign\n", "foreign")

	ids := []string{
		"", "Alpha", "ALPHA-1", "1alpha", "-alpha", "al pha", "al/pha", "al\\pha",
		"..", "../escape", "alpha/sub", "alpha_1", "alpha.1", "alpha..beta", "alpha\x00beta",
		"a" + strings.Repeat("b", 64), "工作区",
	}
	for _, id := range ids {
		if _, err := Create(t.Context(), c.root, id, c.base); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("Create(%q) = %v, want an invalid request", id, err)
		}
	}
	bases := []string{
		"", " ", "HEAD", "main", "refs/heads/main", "HEAD^{commit}",
		c.base[:7], c.base[:39], c.base + "0", strings.ToUpper(c.base),
		strings.Repeat("0", 40), foreign, "--upload-pack=evil",
	}
	for _, base := range bases {
		if _, err := Create(t.Context(), c.root, "alpha-1", base); err == nil {
			t.Fatalf("Create accepted baseline %q", base)
		}
	}
	// Nothing was provisioned by any rejected request.
	if _, err := os.Lstat(filepath.Join(c.root, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("rejected requests left a workspace pool behind: %v", err)
	}
	if out := gitCmd(t, c.root, "branch", "--format=%(refname)"); out != "refs/heads/main" {
		t.Fatalf("rejected requests left branches: %q", out)
	}
	// Only the main worktree root is a provisioning source: neither a
	// subdirectory, a linked worktree, a bare repository nor a plain directory.
	nested := filepath.Join(c.root, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	bare := t.TempDir()
	gitCmd(t, bare, "init", "--quiet", "--bare", ".")
	gitCmd(t, c.root, "worktree", "add", "--quiet", "-b", "linked", filepath.Join(c.root, "linked"), c.base)
	linked := filepath.Join(c.root, "linked")
	for _, root := range []string{nested, linked, bare, t.TempDir(), ""} {
		if _, err := Create(t.Context(), root, "beta", c.base); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("Create from %q = %v, want an invalid source", root, err)
		}
	}
	// Base stays available for a linked worktree root; it pins that checkout.
	if got, err := Base(t.Context(), linked); err != nil || got != c.base {
		t.Fatalf("Base on a linked worktree = %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(c.root, "linked", ".agents")); !os.IsNotExist(err) {
		t.Fatalf("a rejected Create provisioned inside a linked worktree: %v", err)
	}
}

func linkTestDir(t *testing.T, target, link string) {
	t.Helper()
	err := os.Symlink(target, link)
	if err == nil {
		return
	}
	// Most Windows accounts can create NTFS junctions without the privilege
	// required by CreateSymbolicLink. Exercise that path on those machines.
	if runtime.GOOS == "windows" && !strings.ContainsAny(target+link, "&|<>^%!") {
		cmd := exec.CommandContext(t.Context(), "cmd.exe", "/d", "/c", "mklink", "/J", link, target)
		if out, junctionErr := cmd.CombinedOutput(); junctionErr == nil {
			t.Log("using a Windows directory junction")
			return
		} else {
			t.Logf("junction unavailable: %s %v", out, junctionErr)
		}
	}
	t.Skipf("directory links unavailable: %v", err)
}

func TestCreateRefusesExistingData(t *testing.T) {
	t.Run("manual directory", func(t *testing.T) {
		c := newCheckout(t)
		manual := c.workspace("manual")
		if err := os.MkdirAll(manual, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(manual, "notes.txt"), []byte("mine\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Create(t.Context(), c.root, "manual", c.base); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Create over a manual directory = %v", err)
		}
		content, err := os.ReadFile(filepath.Join(manual, "notes.txt"))
		if err != nil || string(content) != "mine\n" {
			t.Fatalf("manual directory was modified: %q, %v", content, err)
		}
		if out := gitCmd(t, c.root, "branch", "--format=%(refname)"); out != "refs/heads/main" {
			t.Fatalf("Create over a manual directory created branches: %q", out)
		}
	})

	t.Run("foreign repository", func(t *testing.T) {
		c := newCheckout(t)
		foreign := c.workspace("foreign")
		if err := os.MkdirAll(foreign, 0o700); err != nil {
			t.Fatal(err)
		}
		gitCmd(t, foreign, "init", "--quiet", "-b", "main", ".")
		gitCmd(t, foreign, "config", "user.name", "Quail Test")
		gitCmd(t, foreign, "config", "user.email", "quail@example.test")
		if err := os.WriteFile(filepath.Join(foreign, "foreign.txt"), []byte("foreign\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitCmd(t, foreign, "add", "foreign.txt")
		gitCmd(t, foreign, "commit", "--quiet", "-m", "foreign")
		head := gitCmd(t, foreign, "rev-parse", "HEAD")
		if _, err := Create(t.Context(), c.root, "foreign", c.base); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Create over a foreign repository = %v", err)
		}
		if got := gitCmd(t, foreign, "rev-parse", "HEAD"); got != head {
			t.Fatalf("foreign repository HEAD moved to %s", got)
		}
		if _, err := os.Stat(filepath.Join(foreign, "foreign.txt")); err != nil {
			t.Fatalf("foreign repository was modified: %v", err)
		}
	})

	t.Run("existing branch", func(t *testing.T) {
		c := newCheckout(t)
		gitCmd(t, c.root, "branch", "qh/taken", c.base)
		if _, err := Create(t.Context(), c.root, "taken", c.base); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Create over an existing branch = %v", err)
		}
		if got := gitCmd(t, c.root, "rev-parse", "--verify", "refs/heads/qh/taken"); got != c.base {
			t.Fatalf("existing branch moved to %s", got)
		}
		if _, err := os.Lstat(c.workspace("taken")); !os.IsNotExist(err) {
			t.Fatalf("Create over an existing branch made a directory: %v", err)
		}
	})

	t.Run("duplicate id", func(t *testing.T) {
		c := newCheckout(t)
		ref, path := c.provision("dup")
		if err := os.WriteFile(filepath.Join(path, "work.txt"), []byte("progress\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Create(t.Context(), c.root, "dup", c.base); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("second Create of the same id = %v", err)
		}
		if _, err := os.Stat(filepath.Join(path, "work.txt")); err != nil {
			t.Fatalf("existing workspace was modified: %v", err)
		}
		if got, err := Resolve(t.Context(), c.root, ref); err != nil || got != path {
			t.Fatalf("existing workspace stopped resolving: %q, %v", got, err)
		}
	})

	t.Run("stale registration", func(t *testing.T) {
		c := newCheckout(t)
		_, path := c.provision("gone")
		// The workspace disappeared with its record and its branch, but Git
		// still registers the worktree: provisioning must refuse, not prune.
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(c.record("gone")); err != nil {
			t.Fatal(err)
		}
		gitCmd(t, c.root, "update-ref", "-d", "refs/heads/qh/gone")
		if _, err := Create(t.Context(), c.root, "gone", c.base); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Create over a stale registration = %v", err)
		}
		if _, err := os.Stat(filepath.Join(c.root, ".git", "worktrees", "gone", "gitdir")); err != nil {
			t.Fatalf("Git administration data was removed: %v", err)
		}
		if _, err := os.Lstat(c.workspace("gone")); !os.IsNotExist(err) {
			t.Fatalf("a stale registration was reused: %v", err)
		}
	})

	t.Run("pool is a link", func(t *testing.T) {
		c := newCheckout(t)
		elsewhere := t.TempDir()
		if err := os.MkdirAll(filepath.Join(c.root, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(c.root, ".agents", "worktrees")
		linkTestDir(t, elsewhere, link)
		if _, err := Create(t.Context(), c.root, "linked", c.base); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Create through a linked pool = %v", err)
		}
		entries, err := os.ReadDir(elsewhere)
		if err != nil || len(entries) != 0 {
			t.Fatalf("a rejected Create wrote through the link: %v %v", entries, err)
		}
	})
}

func TestResolveRefusesTampering(t *testing.T) {
	t.Run("generation", func(t *testing.T) {
		c := newCheckout(t)
		ref, _ := c.provision("alpha")
		stale := ref
		stale.Version = strings.Repeat("0", 32)
		if _, err := Resolve(t.Context(), c.root, stale); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("stale generation = %v", err)
		}
		if _, err := Resolve(t.Context(), c.root, core.WorkspaceRef{ID: "alpha"}); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("missing version = %v", err)
		}
		unknown := core.WorkspaceRef{ID: "unknown", Version: ref.Version}
		if _, err := Resolve(t.Context(), c.root, unknown); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("unknown workspace = %v", err)
		}
		remote := ref
		remote.NodeID = "node-2"
		if _, err := Resolve(t.Context(), c.root, remote); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("remote reference = %v", err)
		}
		for _, id := range []string{"", "../alpha", "Alpha", "a/b", strings.Repeat("a", 65)} {
			if _, err := Resolve(t.Context(), c.root, core.WorkspaceRef{ID: id, Version: ref.Version}); !errors.Is(err, core.ErrInvalid) {
				t.Fatalf("Resolve(%q) = %v", id, err)
			}
		}
	})

	t.Run("hand edited record", func(t *testing.T) {
		for name, edit := range map[string]func(*record){
			"path":     func(r *record) { r.Path = r.Path + "-elsewhere" },
			"relative": func(r *record) { r.Path = filepath.Join("..", "..", "escape") },
			"admin":    func(r *record) { r.Admin = "../.." },
			"baseline": func(r *record) { r.Base = strings.Repeat("0", 40) },
			"branch":   func(r *record) { r.Branch = "refs/heads/other" },
			"identity": func(r *record) { r.ID = "someone-else" },
		} {
			t.Run(name, func(t *testing.T) {
				c := newCheckout(t)
				ref, _ := c.provision("alpha")
				data, err := os.ReadFile(c.record("alpha"))
				if err != nil {
					t.Fatal(err)
				}
				var rec record
				if err := json.Unmarshal(data, &rec); err != nil {
					t.Fatal(err)
				}
				edit(&rec)
				edited, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(c.record("alpha"), edited, 0o600); err != nil {
					t.Fatal(err)
				}
				if path, err := Resolve(t.Context(), c.root, ref); err == nil || path != "" {
					t.Fatalf("Resolve accepted an edited record: %q", path)
				}
			})
		}
	})

	t.Run("hand edited pointer", func(t *testing.T) {
		c := newCheckout(t)
		ref, path := c.provision("alpha")
		_, other := c.provision("beta")
		// Point the workspace at another worktree's administration directory.
		pointer := "gitdir: " + filepath.Join(c.root, ".git", "worktrees", "beta") + "\n"
		if err := os.WriteFile(filepath.Join(path, ".git"), []byte(pointer), 0o600); err != nil {
			t.Fatal(err)
		}
		if resolved, err := Resolve(t.Context(), c.root, ref); err == nil || resolved != "" {
			t.Fatalf("Resolve accepted a swapped pointer: %q", resolved)
		}
		// The other workspace is untouched.
		if got := gitCmd(t, other, "rev-parse", "--show-toplevel"); !samePath(got, other) {
			t.Fatalf("sibling workspace was damaged: %q", got)
		}
	})

	t.Run("branch and layout", func(t *testing.T) {
		c := newCheckout(t)
		ref, path := c.provision("alpha")
		// A workspace that left its own branch is no longer this workspace.
		gitCmd(t, path, "checkout", "--quiet", "-b", "elsewhere")
		if _, err := Resolve(t.Context(), c.root, ref); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Resolve after a branch switch = %v", err)
		}
		gitCmd(t, path, "checkout", "--quiet", "--detach")
		if _, err := Resolve(t.Context(), c.root, ref); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Resolve on a detached workspace = %v", err)
		}
		gitCmd(t, path, "checkout", "--quiet", "qh/alpha")
		if got, err := Resolve(t.Context(), c.root, ref); err != nil || got != path {
			t.Fatalf("Resolve after returning to the branch = %q, %v", got, err)
		}
		// A workspace moved away from its recorded directory is refused.
		moved := path + "-moved"
		if err := os.Rename(path, moved); err != nil {
			t.Fatal(err)
		}
		if _, err := Resolve(t.Context(), c.root, ref); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Resolve after a move = %v", err)
		}
		if err := os.Rename(moved, path); err != nil {
			t.Fatal(err)
		}
		// A deleted branch breaks the identity even while the directory stays.
		gitCmd(t, c.root, "update-ref", "-d", "refs/heads/qh/alpha")
		if _, err := Resolve(t.Context(), c.root, ref); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Resolve without the branch = %v", err)
		}
	})

	t.Run("missing record", func(t *testing.T) {
		c := newCheckout(t)
		ref, _ := c.provision("alpha")
		if err := os.Remove(c.record("alpha")); err != nil {
			t.Fatal(err)
		}
		if _, err := Resolve(t.Context(), c.root, ref); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("Resolve without a record = %v", err)
		}
	})

	t.Run("workspace is a link", func(t *testing.T) {
		c := newCheckout(t)
		ref, path := c.provision("alpha")
		real := path + "-real"
		if err := os.Rename(path, real); err != nil {
			t.Fatal(err)
		}
		linkTestDir(t, real, path)
		if _, err := Resolve(t.Context(), c.root, ref); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("Resolve through a link = %v", err)
		}
	})

	t.Run("another repository", func(t *testing.T) {
		mine := newCheckout(t)
		theirs := newCheckout(t)
		ref, path := theirs.provision("alpha")
		if resolved, err := Resolve(t.Context(), mine.root, ref); err == nil || resolved != "" {
			t.Fatalf("Resolve accepted a foreign reference: %q", resolved)
		}
		// The foreign workspace itself is intact.
		if _, err := Resolve(t.Context(), theirs.root, ref); err != nil {
			t.Fatalf("foreign workspace was damaged: %v", err)
		}
		if _, err := os.Stat(filepath.Join(path, "tracked.txt")); err != nil {
			t.Fatalf("foreign workspace was damaged: %v", err)
		}
	})

	t.Run("root is not the main worktree", func(t *testing.T) {
		c := newCheckout(t)
		ref, path := c.provision("alpha")
		if _, err := Resolve(t.Context(), path, ref); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("Resolve from inside the workspace = %v", err)
		}
	})
}

func TestResolveRejectsRecreatedCheckout(t *testing.T) {
	c := newCheckout(t)
	ref, dir := c.provision("replaceable")
	// An external Git client can reuse the same worktree path, branch and
	// administrative name. The old lease must not authorize this checkout.
	gitCmd(t, c.root, "worktree", "remove", dir)
	gitCmd(t, c.root, "worktree", "add", dir, "qh/"+ref.ID)
	if got, err := Resolve(t.Context(), c.root, ref); !errors.Is(err, core.ErrConflict) || got != "" {
		t.Fatalf("old workspace accepted after replacement: %q, %v", got, err)
	}
}

func TestResolveSurvivesCommitsAndReopen(t *testing.T) {
	c := newCheckout(t)
	ref, path := c.provision("alpha")
	// A persisted reference carries only strings.
	stored, err := json.Marshal(ref)
	if err != nil {
		t.Fatal(err)
	}
	var restored core.WorkspaceRef
	if err := json.Unmarshal(stored, &restored); err != nil {
		t.Fatal(err)
	}
	// Work in the workspace: commits move HEAD, add files and untracked state.
	if err := os.WriteFile(filepath.Join(path, "tracked.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "new.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, path, "add", "tracked.txt", "new.txt")
	gitCmd(t, path, "commit", "--quiet", "-m", "work")
	if got, err := Resolve(t.Context(), c.root, restored); err != nil || got != path {
		t.Fatalf("Resolve after commits = %q, %v", got, err)
	}
	// Two workspaces never share a directory, a branch or a checkout.
	second, secondPath := c.provision("beta")
	if secondPath == path {
		t.Fatal("two workspaces share a directory")
	}
	if got := gitCmd(t, secondPath, "rev-parse", "HEAD"); got != c.base {
		t.Fatalf("second workspace HEAD = %s, want %s", got, c.base)
	}
	if got, err := Resolve(t.Context(), c.root, second); err != nil || got != secondPath {
		t.Fatalf("Resolve(beta) = %q, %v", got, err)
	}
	// The source checkout never saw the work.
	if out := gitCmd(t, c.root, "status", "--porcelain"); out != "" {
		t.Fatalf("source checkout is dirty: %q", out)
	}
	if content, err := os.ReadFile(filepath.Join(c.root, "tracked.txt")); err != nil || string(content) != "base\n" {
		t.Fatalf("source file changed: %q, %v", content, err)
	}
}

func TestCreateIsolatesHostGitState(t *testing.T) {
	c := newCheckout(t)
	host := newCheckout(t)

	// The host repository is configured with a hook that would leave a marker.
	hooks := filepath.Join(t.TempDir(), "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "hook-ran")
	script := "#!/bin/sh\necho ran > '" + filepath.ToSlash(marker) + "'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, c.root, "config", "core.hooksPath", hooks)
	gitCmd(t, c.root, "config", "core.fsmonitor", "false")

	// Inherited Git state points somewhere else entirely.
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[core]\n\thooksPath = "+filepath.ToSlash(hooks)+"\n[protocol]\n\tallow = always\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"GIT_DIR":                          filepath.Join(host.root, ".git"),
		"GIT_WORK_TREE":                    host.root,
		"GIT_INDEX_FILE":                   filepath.Join(host.root, ".git", "index"),
		"GIT_COMMON_DIR":                   filepath.Join(host.root, ".git"),
		"GIT_OBJECT_DIRECTORY":             filepath.Join(host.root, ".git", "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": filepath.Join(host.root, ".git", "objects"),
		"GIT_CONFIG_GLOBAL":                global,
		"GIT_CONFIG_NOSYSTEM":              "0",
		"GIT_CONFIG_PARAMETERS":            "'core.hooksPath=" + filepath.ToSlash(hooks) + "'",
		"GIT_TEMPLATE_DIR":                 filepath.Join(t.TempDir(), "templates"),
	} {
		t.Setenv(name, value)
	}

	ref, err := Create(t.Context(), c.root, "alpha", c.base)
	if err != nil {
		t.Fatalf("Create with a hostile environment: %v", err)
	}
	path, err := Resolve(t.Context(), c.root, ref)
	if err != nil {
		t.Fatalf("Resolve with a hostile environment: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a hook ran during provisioning: %v", err)
	}
	if got := gitCmd(t, path, "rev-parse", "HEAD"); got != c.base {
		t.Fatalf("workspace HEAD = %s", got)
	}
	// The host repository the environment pointed at was never touched.
	if _, err := os.Lstat(filepath.Join(host.root, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("provisioning leaked into the inherited repository: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(host.root, ".git", recordDirName)); !os.IsNotExist(err) {
		t.Fatalf("a record was written into the inherited repository: %v", err)
	}
	if out := gitCmd(t, host.root, "branch", "--format=%(refname)"); out != "refs/heads/main" {
		t.Fatalf("a branch was created in the inherited repository: %q", out)
	}
}

func TestCreateSkipsRepositoryFilters(t *testing.T) {
	c := newCheckout(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "filter-ran")
	script := filepath.Join(dir, "filter.sh")
	body := "#!/bin/sh\necho ran > '" + filepath.ToSlash(marker) + "'\ncat\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	filter := "sh '" + filepath.ToSlash(script) + "'"
	gitCmd(t, c.root, "config", "filter.evil.clean", filter)
	gitCmd(t, c.root, "config", "filter.evil.smudge", filter)
	gitCmd(t, c.root, "config", "filter.evil.required", "true")
	if err := os.WriteFile(filepath.Join(c.root, ".gitattributes"), []byte("*.filterme filter=evil\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.root, "data.filterme"), []byte("raw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, c.root, "add", ".gitattributes", "data.filterme")
	gitCmd(t, c.root, "commit", "--quiet", "-m", "attributes")
	c.base = gitCmd(t, c.root, "rev-parse", "HEAD")

	// Control: a plain checkout of this baseline does run the configured filter.
	scratch := filepath.Join(c.root, "scratch")
	gitCmd(t, c.root, "worktree", "add", "--quiet", "--detach", scratch, c.base)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the control checkout did not run the filter: %v", err)
	}
	gitCmd(t, c.root, "worktree", "remove", "--force", scratch)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	c.provision("alpha")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("provisioning ran a repository filter: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(c.workspace("alpha"), "data.filterme"))
	if err != nil || string(content) != "raw\n" {
		t.Fatalf("workspace content = %q, %v", content, err)
	}
}

func TestCreateLeavesSourceCheckoutIntact(t *testing.T) {
	c := newCheckout(t)
	before := map[string]string{
		"head":    gitCmd(t, c.root, "rev-parse", "HEAD"),
		"status":  gitCmd(t, c.root, "status", "--porcelain"),
		"index":   gitCmd(t, c.root, "ls-files", "-s"),
		"refs":    gitCmd(t, c.root, "for-each-ref", "--format=%(refname) %(objectname)"),
		"branch":  gitCmd(t, c.root, "symbolic-ref", "HEAD"),
		"stash":   gitCmd(t, c.root, "stash", "list"),
		"tracked": gitCmd(t, c.root, "hash-object", "tracked.txt"),
	}
	ref, path := c.provision("alpha")
	for name, want := range before {
		var got string
		switch name {
		case "head":
			got = gitCmd(t, c.root, "rev-parse", "HEAD")
		case "status":
			got = gitCmd(t, c.root, "status", "--porcelain")
		case "index":
			got = gitCmd(t, c.root, "ls-files", "-s")
		case "branch":
			got = gitCmd(t, c.root, "symbolic-ref", "HEAD")
		case "stash":
			got = gitCmd(t, c.root, "stash", "list")
		case "tracked":
			got = gitCmd(t, c.root, "hash-object", "tracked.txt")
		case "refs":
			got = gitCmd(t, c.root, "for-each-ref", "--format=%(refname) %(objectname)", "--exclude=refs/heads/qh/*")
		}
		if got != want {
			t.Fatalf("source %s changed: %q, want %q", name, got, want)
		}
	}
	// The pool is the only addition, and it stays invisible to Git.
	entries, err := os.ReadDir(c.root)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if got := strings.Join(names, ","); got != ".agents,.git,tracked.txt" {
		t.Fatalf("source checkout entries = %s", got)
	}
	if out := gitCmd(t, c.root, "status", "--porcelain"); out != "" {
		t.Fatalf("the workspace pool shows up in the source checkout: %q", out)
	}
	// The ignore file is written only for a pool this call created.
	ignore := filepath.Join(c.root, ".agents", "worktrees", ".gitignore")
	if content, err := os.ReadFile(ignore); err != nil || string(content) != "*\n" {
		t.Fatalf("pool ignore = %q, %v", content, err)
	}
	if err := os.WriteFile(ignore, []byte("custom\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(t.Context(), c.root, "beta", c.base); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(ignore); err != nil || string(content) != "custom\n" {
		t.Fatalf("an existing pool ignore was rewritten: %q, %v", content, err)
	}
	if _, err := Resolve(t.Context(), c.root, ref); err != nil {
		t.Fatalf("Resolve after the second workspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, "tracked.txt")); err != nil {
		t.Fatalf("first workspace was disturbed: %v", err)
	}
}

func TestCreateKeepsPreparedPool(t *testing.T) {
	c := newCheckout(t)
	pool := filepath.Join(c.root, ".agents", "worktrees")
	if err := os.MkdirAll(pool, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(t.Context(), c.root, "alpha", c.base); err != nil {
		t.Fatal(err)
	}
	// The caller already owned the pool, so no ignore file is imposed on it.
	if _, err := os.Lstat(filepath.Join(pool, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf("an existing pool gained an ignore file: %v", err)
	}
}

func TestCreateConcurrent(t *testing.T) {
	c := newCheckout(t)

	ids := []string{"one", "two", "three", "four", "five", "six"}
	var wg sync.WaitGroup
	errs := make([]error, len(ids))
	refs := make([]core.WorkspaceRef, len(ids))
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			refs[i], errs[i] = Create(t.Context(), c.root, id, c.base)
		}()
	}
	wg.Wait()
	for i, id := range ids {
		if errs[i] != nil {
			t.Fatalf("Create(%q): %v", id, errs[i])
		}
		if path, err := Resolve(t.Context(), c.root, refs[i]); err != nil || path != c.workspace(id) {
			t.Fatalf("Resolve(%q) = %q, %v", id, path, err)
		}
		if got := gitCmd(t, c.workspace(id), "rev-parse", "HEAD"); got != c.base {
			t.Fatalf("workspace %q HEAD = %s", id, got)
		}
	}
	if got := strings.Count(gitCmd(t, c.root, "worktree", "list", "--porcelain"), "\nworktree ") + 1; got != len(ids)+1 {
		t.Fatalf("registered worktrees = %d, want %d", got, len(ids)+1)
	}

	// A contended id resolves to exactly one workspace: the losers conflict
	// instead of taking over the winner's directory.
	const same = "contended"
	winners := 0
	results := make([]error, len(ids))
	var contest sync.WaitGroup
	var mu sync.Mutex
	for i := range ids {
		contest.Add(1)
		go func() {
			defer contest.Done()
			_, err := Create(t.Context(), c.root, same, c.base)
			results[i] = err
			mu.Lock()
			if err == nil {
				winners++
			}
			mu.Unlock()
		}()
	}
	contest.Wait()
	if winners != 1 {
		t.Fatalf("winners = %d, want 1 (errors: %v)", winners, results)
	}
	for _, err := range results {
		if err != nil && !errors.Is(err, core.ErrConflict) {
			t.Fatalf("contended Create failed with %v, want a conflict", err)
		}
	}
	data, err := os.ReadFile(c.record(same))
	if err != nil {
		t.Fatal(err)
	}
	var rec record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if path, err := Resolve(t.Context(), c.root, core.WorkspaceRef{ID: same, Version: rec.Version}); err != nil || path != c.workspace(same) {
		t.Fatalf("Resolve(%q) = %q, %v", same, path, err)
	}
	if got := gitCmd(t, c.workspace(same), "rev-parse", "HEAD"); got != c.base {
		t.Fatalf("contended workspace HEAD = %s", got)
	}
}

func TestLockRefusesForeignWriter(t *testing.T) {
	c := newCheckout(t)
	previous := lockTimeout
	lockTimeout = 200 * time.Millisecond
	t.Cleanup(func() { lockTimeout = previous })

	dir := filepath.Join(c.root, ".git", recordDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockFile := filepath.Join(dir, ".lock")
	if err := os.WriteFile(lockFile, []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(t.Context(), c.root, "alpha", c.base); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("Create while another writer holds the lock = %v", err)
	}
	// The foreign lock is left exactly as it was found, and nothing was made.
	if content, err := os.ReadFile(lockFile); err != nil || string(content) != "999999\n" {
		t.Fatalf("foreign lock = %q, %v", content, err)
	}
	if _, err := os.Lstat(c.workspace("alpha")); !os.IsNotExist(err) {
		t.Fatalf("a locked Create provisioned a workspace: %v", err)
	}
	if out := gitCmd(t, c.root, "branch", "--format=%(refname)"); out != "refs/heads/main" {
		t.Fatalf("a locked Create created branches: %q", out)
	}
	if err := os.Remove(lockFile); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(t.Context(), c.root, "alpha", c.base); err != nil {
		t.Fatalf("Create after the lock cleared: %v", err)
	}
}

func TestResolveRejectsContextCancellation(t *testing.T) {
	c := newCheckout(t)
	ref, _ := c.provision("alpha")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if path, err := Resolve(ctx, c.root, ref); err == nil || path != "" {
		t.Fatalf("Resolve with a cancelled context = %q", path)
	}
	if _, err := Create(ctx, c.root, "beta", c.base); err == nil {
		t.Fatal("Create with a cancelled context succeeded")
	}
}

// A workspace name may never introduce a character that is not part of its
// documented alphabet, including multi-byte input.
func TestValidateIDAlphabet(t *testing.T) {
	for _, id := range []string{"alpha", "a", "a-", "a-1-2-3"} {
		if err := validateID(id); err != nil {
			t.Fatalf("validateID(%q) = %v", id, err)
		}
	}
	for _, id := range []string{"ábc", "a\u00a0b", "a\tb", "a\nb", string(rune(utf8.RuneError))} {
		if err := validateID(id); err == nil {
			t.Fatalf("validateID(%q) accepted an unsafe name", id)
		}
	}
}
