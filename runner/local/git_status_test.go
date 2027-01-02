package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/gitstate"
)

// BenchmarkGitStartup compares the two current entry points on the same
// offline checkout. The status case includes the actual untracked-file walk.
func BenchmarkGitStartup(b *testing.B) {
	root := b.TempDir()
	cmd := exec.CommandContext(b.Context(), "git", "init", "-q", "-b", "main", ".")
	cmd.Dir, cmd.Env = root, b0Env()
	if err := cmd.Run(); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "untracked"), []byte("fixture"), 0600); err != nil {
		b.Fatal(err)
	}
	r, err := New(Config{Root: root})
	if err != nil {
		b.Fatal(err)
	}
	defer r.Close()
	b.Run("root", func(b *testing.B) {
		for b.Loop() {
			if _, err := r.GitRoot(b.Context(), core.WorkspaceRef{}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("status", func(b *testing.B) {
		for b.Loop() {
			v, err := r.GitStatus(b.Context(), core.WorkspaceRef{})
			if err != nil || !slices.Contains(v.Untracked, "untracked") {
				b.Fatalf("status = %+v, %v", v, err)
			}
		}
	})
}

func TestGitRootChecksCheckoutWithoutReadingIndex(t *testing.T) {
	f := b0Setup(t, false)
	ctx := t.Context()
	ref := core.WorkspaceRef{}
	// A status scan would fail. Root validation still works on an unborn
	// repository with an index that Git cannot parse.
	f.write(".git/index", "broken index")
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	if root, err := f.runner.GitRoot(ctx, ref); err != nil || root != f.runner.cfg.Root {
		t.Fatalf("GitRoot = %q, %v", root, err)
	}
	if _, err := f.runner.GitStatus(ctx, ref); err == nil {
		t.Fatal("status did not inspect the invalid index")
	}
	f.write("nested/child", "file")
	sub := b0RunnerOn(t, filepath.Join(f.root, "nested"), "", false)
	if _, err := sub.GitRoot(ctx, ref); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("discovered parent repository: %v", err)
	}
	if _, err := f.runner.GitRoot(ctx, core.WorkspaceRef{ID: "foreign"}); err == nil {
		t.Fatal("accepted an unknown workspace")
	}
	t.Run("linked marker", func(t *testing.T) {
		target, link := filepath.Join(f.root, ".git"), filepath.Join(sub.cfg.Root, ".git")
		if err := os.Symlink(target, link); err != nil {
			if runtime.GOOS != "windows" || strings.ContainsAny(target+link, "&|<>^%!") {
				t.Skipf("directory links unavailable: %v", err)
			}
			// Windows can create junctions without the symlink privilege.
			cmd := exec.CommandContext(ctx, "cmd.exe", "/d", "/c", "mklink", "/J", link, target)
			if err := cmd.Run(); err != nil {
				t.Skipf("directory junction unavailable: %v", err)
			}
		}
		if _, err := sub.GitRoot(ctx, ref); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("followed a linked .git directory: %v", err)
		}
	})
}

func TestGitRootRejectsRedirectAndFailedScanIsNotCached(t *testing.T) {
	f := b0Setup(t, false)
	ctx, ref := t.Context(), core.WorkspaceRef{}
	f.git("config", "core.worktree", t.TempDir())
	if _, err := f.runner.GitRoot(ctx, ref); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("redirected checkout accepted: %v", err)
	}
	if _, err := f.runner.GitStatus(ctx, ref); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("redirected status accepted: %v", err)
	}
	f.git("config", "--unset", "core.worktree")
	f.write("new", "after error")
	if v, err := f.runner.GitStatus(ctx, ref); err != nil || !slices.Contains(v.Untracked, "new") {
		t.Fatalf("did not retry after failure: %+v, %v", v, err)
	}
}

type statusAnswer struct {
	value GitStatus
	err   error
}

func startStatus(ctx context.Context, r *Runner, read statusReader) <-chan statusAnswer {
	answer := make(chan statusAnswer, 1)
	go func() {
		v, err := r.gitStatus(ctx, core.WorkspaceRef{}, read)
		answer <- statusAnswer{v, err}
	}()
	return answer
}

func waitForReaders(t *testing.T, r *Runner, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s := &r.statusReads
		s.mu.Lock()
		n := 0
		if c := s.active[gitKey{root: r.root}]; c != nil {
			n = c.waiters
		}
		s.mu.Unlock()
		if n == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("status subscribers = %d, want %d", n, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGitStatusSharesOnlyOverlappingReads(t *testing.T) {
	r := b0Setup(t, false).runner
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var scans atomic.Int32
	release := make(chan struct{})
	read := func(work context.Context, root string) (gitstate.Status, error) {
		scans.Add(1)
		select {
		case <-work.Done():
			return gitstate.Status{}, work.Err()
		case <-release:
		}
		return gitstate.Status{Root: root, Staged: []gitstate.Change{{Path: "s"}}, Unstaged: []gitstate.Change{{Path: "u"}}, Untracked: []string{"file"}, Conflicts: []string{"conflict"}}, nil
	}
	leader, leave := context.WithCancel(ctx)
	defer leave()
	first := startStatus(leader, r, read)
	waitForReaders(t, r, 1)
	a, b := startStatus(ctx, r, read), startStatus(ctx, r, read)
	waitForReaders(t, r, 3)
	leave()
	if result := <-first; !errors.Is(result.err, context.Canceled) {
		t.Fatalf("leader cancellation = %v", result.err)
	}
	close(release)
	x, y := <-a, <-b
	if scans.Load() != 1 || x.err != nil || y.err != nil {
		t.Fatalf("scans = %d, errors = %v, %v", scans.Load(), x.err, y.err)
	}
	x.value.Staged[0].Path, x.value.Unstaged[0].Path = "changed", "changed"
	x.value.Untracked[0], x.value.Conflicts[0] = "changed", "changed"
	if y.value.Staged[0].Path != "s" || y.value.Unstaged[0].Path != "u" || y.value.Untracked[0] != "file" || y.value.Conflicts[0] != "conflict" {
		t.Fatal("concurrent results alias each other")
	}
	waitForReaders(t, r, 0)
	if _, err := r.gitStatus(ctx, core.WorkspaceRef{}, read); err != nil || scans.Load() != 2 {
		t.Fatalf("finished result was cached: scans=%d err=%v", scans.Load(), err)
	}
}

func TestGitStatusDoesNotJoinAcrossChanges(t *testing.T) {
	for _, change := range []string{"write", "replace-marker", "worktree"} {
		t.Run(change, func(t *testing.T) {
			f := b0Setup(t, change == "worktree")
			r := f.runner
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			ref := core.WorkspaceRef{}
			if change == "worktree" {
				f.write("tracked", "initial")
				child, err := r.CreateWorkspace(ctx, "isolated", f.commit("initial"))
				if err != nil {
					t.Fatal(err)
				}
				ref = child
			}
			release := make(chan struct{})
			old := startStatus(ctx, r, func(work context.Context, root string) (gitstate.Status, error) {
				select {
				case <-release:
					return gitstate.Status{Root: root, Clean: true}, nil
				case <-work.Done():
					return gitstate.Status{}, work.Err()
				}
			})
			waitForReaders(t, r, 1)
			switch change {
			case "write":
				_, err := r.Run(ctx, core.ToolContext{Root: r.cfg.Root, Mode: core.WorkspaceWrite, Call: core.ToolCall{Tool: core.ToolRef{Name: "write_file"}, Args: json.RawMessage(`{"path":"new","content":"written","expected_version":"absent"}`)}})
				if err != nil {
					t.Fatal(err)
				}
			case "replace-marker":
				if err := os.Rename(filepath.Join(f.root, ".git"), filepath.Join(f.base, "previous")); err != nil {
					t.Fatal(err)
				}
				f.git("init", "-q", "-b", "new")
				f.write("new", "replacement")
			case "worktree":
				child, err := r.GitRoot(ctx, ref)
				if err != nil || child == r.cfg.Root {
					t.Fatalf("child GitRoot = %q, %v", child, err)
				}
				b0Write(t, child, "new", "child")
			}
			fresh, err := r.GitStatus(ctx, ref)
			close(release)
			previous := <-old
			if err != nil || fresh.Clean || !slices.Contains(fresh.Untracked, "new") {
				t.Fatalf("new request got stale status %+v, %v", fresh, err)
			}
			if change == "worktree" {
				if previous.err != nil || !previous.value.Clean {
					t.Fatalf("child query affected the main checkout: %+v", previous)
				}
			} else if !errors.Is(previous.err, core.ErrConflict) {
				t.Fatalf("returned an old status across %s: %v", change, previous.err)
			}
		})
	}
}

func TestGitStatusLastSubscriberAndCloseCancelWork(t *testing.T) {
	for _, closing := range []bool{false, true} {
		r := b0Setup(t, false).runner
		ctx, cancel := context.WithCancel(t.Context())
		started := make(chan context.Context, 1)
		answer := startStatus(ctx, r, func(work context.Context, _ string) (gitstate.Status, error) {
			started <- work
			<-work.Done()
			return gitstate.Status{}, work.Err()
		})
		work := <-started
		want := context.Canceled
		if closing {
			want = os.ErrClosed
			if err := r.Close(); err != nil {
				cancel()
				t.Fatal(err)
			}
		} else {
			cancel()
		}
		result := <-answer
		cancel()
		if !errors.Is(result.err, want) || work.Err() != context.Canceled {
			t.Fatalf("closing=%v, caller=%v, command=%v", closing, result.err, work.Err())
		}
		waitForReaders(t, r, 0)
	}
}
