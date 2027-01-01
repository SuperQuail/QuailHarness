package checkpoint

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func fixture(t *testing.T) (*Store, string) {
	t.Helper()
	s, err := Open(t.TempDir())
	must(t, err)
	return s, t.TempDir()
}
func write(t *testing.T, root, p, b string) {
	t.Helper()
	name := filepath.Join(root, p)
	must(t, os.MkdirAll(filepath.Dir(name), 0755))
	must(t, os.WriteFile(name, []byte(b), 0644))
}
func check(t *testing.T, root, p, want string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, p))
	must(t, err)
	if string(b) != want {
		t.Fatalf("%s: got %q, want %q", p, b, want)
	}
}
func snap(t *testing.T, s *Store, root string) string {
	t.Helper()
	v, err := s.Capture(t.Context(), root, Options{})
	must(t, err)
	return v.ID
}
func plan(t *testing.T, s *Store, a, b, c string) Plan {
	t.Helper()
	p, err := s.Plan(t.Context(), a, b, c)
	must(t, err)
	return p
}
func apply(t *testing.T, s *Store, root string, p Plan, r map[string][]byte) string {
	t.Helper()
	v, err := s.Apply(t.Context(), root, p, r, Options{})
	must(t, err)
	if snap(t, s, root) != v.ID {
		t.Fatal("snapshot mismatch")
	}
	return v.ID
}

func TestPersistDedupIntegrity(t *testing.T) {
	s, root := fixture(t)
	ctx := t.Context()
	write(t, root, "one", "same")
	write(t, root, "two", "same")
	id := snap(t, s, root)
	s, err := Open(s.dir)
	must(t, err)
	if snap(t, s, root) != id {
		t.Fatal("unstable id")
	}
	blobs, err := filepath.Glob(filepath.Join(s.dir, "blob-*"))
	must(t, err)
	if len(blobs) != 1 {
		t.Fatal(blobs)
	}
	check(t, s.dir, filepath.Base(blobs[0]), "same")
	if _, err = s.Read(ctx, id, "absent"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, bad := range []string{"../one", "/one", "C:/one", "one:stream", "a\\one", "./one", ""} {
		if _, err = s.Read(ctx, id, bad); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("bad path %q: %v", bad, err)
		}
	}
	for _, op := range []func() error{func() error { return os.WriteFile(blobs[0], []byte("evil"), 0600) }, func() error { return os.Remove(blobs[0]) }, func() error { return os.Remove(filepath.Join(s.dir, "tree-"+id)) }} {
		must(t, op())
		if _, err = s.Read(ctx, id, "one"); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("corruption mistaken for absence: %v", err)
		}
	}
}
func TestLimitsAndExclusions(t *testing.T) {
	root := t.TempDir()
	s, err := Open(filepath.Join(root, "objects"))
	must(t, err)
	for _, p := range []string{".git/config", ".agents/worktrees/w/x", ".env.local", ".alma-snapshots/a", ".qh-stage-interrupted", ".ssh/config", "a/node_modules/b", "private/x", "secret.pem"} {
		write(t, root, p, "private")
	}
	write(t, root, "a/ok", "yes")
	opts := Options{Exclude: []string{"private"}}
	v, err := s.Capture(t.Context(), root, opts)
	must(t, err)
	files, err := s.load(v.ID)
	must(t, err)
	if len(files) != 3 || files["a/ok"].Hash == "" {
		t.Fatal(files)
	}
	f, err := os.Create(filepath.Join(root, "huge"))
	must(t, err)
	must(t, f.Truncate(maxObjectBytes+1))
	must(t, f.Close())
	if _, err = s.Capture(t.Context(), root, opts); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatal(err)
	}
}
func TestRoundTrip(t *testing.T) {
	s, root := fixture(t)
	ctx := t.Context()
	write(t, root, "old", "obsolete")
	write(t, root, "file", "a")
	a := snap(t, s, root)
	must(t, os.Remove(filepath.Join(root, "old")))
	write(t, root, "file", "b")
	write(t, root, "sub/bin", "\x00\xff")
	must(t, os.Mkdir(filepath.Join(root, "empty"), 0755))
	b := snap(t, s, root)
	changes, err := s.Changes(ctx, a, b)
	must(t, err)
	if len(changes) != 5 || changes[1].Kind != "modify" || changes[2].Kind != "delete" {
		t.Fatal(changes)
	}
	dst := t.TempDir()
	must(t, s.Materialize(ctx, a, dst))
	if err = s.Materialize(ctx, b, dst); err == nil {
		t.Fatal("nonempty root accepted")
	}
	check(t, dst, "file", "a")
	for _, pair := range [][2]string{{a, b}, {b, a}, {a, b}} {
		p := plan(t, s, pair[0], pair[1], pair[0])
		if got := apply(t, s, dst, p, nil); got != pair[1] {
			t.Fatal(got)
		}
	}
	check(t, dst, "sub/bin", "\x00\xff")
}
func TestPreviewMergeAndStale(t *testing.T) {
	s, root := fixture(t)
	ctx := t.Context()
	write(t, root, "x", "a\r\nb\r\nc\r\nd")
	a := snap(t, s, root)
	write(t, root, "x", "A\r\nb\r\nc\r\nD")
	b := snap(t, s, root)
	write(t, root, "x", "a\r\nB\r\nc\r\nd")
	c := snap(t, s, root)
	p := plan(t, s, a, b, c)
	v, err := s.Preview(ctx, p, nil)
	must(t, err)
	if snap(t, s, root) != c {
		t.Fatal("preview modified workspace")
	}
	data, err := s.Read(ctx, v.ID, "x")
	must(t, err)
	if string(data) != "A\r\nB\r\nc\r\nD" {
		t.Fatal(string(data))
	}
	write(t, root, "other", "drift")
	if _, err = s.Apply(ctx, root, p, nil, Options{}); err == nil {
		t.Fatal("accepted stale plan")
	}
	check(t, root, "x", "a\r\nB\r\nc\r\nd")
	must(t, os.Remove(filepath.Join(root, "other")))
	if got := apply(t, s, root, p, nil); got != v.ID {
		t.Fatal(got)
	}
	p.Changes[0].Path = "../escape"
	if _, err = s.Preview(ctx, p, nil); err == nil {
		t.Fatal("forged plan accepted")
	}
}
func TestConflictResolution(t *testing.T) {
	s, root := fixture(t)
	for _, p := range []string{"text", "safe", "bin"} {
		write(t, root, p, "base")
	}
	a := snap(t, s, root)
	write(t, root, "text", "theirs")
	write(t, root, "bin", "\x00theirs")
	write(t, root, "safe", "update")
	b := snap(t, s, root)
	write(t, root, "safe", "base")
	write(t, root, "text", "ours")
	write(t, root, "bin", "\x00ours")
	c := snap(t, s, root)
	p := plan(t, s, a, b, c)
	if len(p.Conflicts) != 2 {
		t.Fatal(p)
	}
	for _, r := range []map[string][]byte{nil, {"bin": nil}, {"text": nil, "safe": nil}, {"text": nil, "bin": nil, "safe": nil}} {
		if _, err := s.Apply(t.Context(), root, p, r, Options{}); err == nil || snap(t, s, root) != c {
			t.Fatal("invalid resolution modified tree")
		}
	}
	apply(t, s, root, p, map[string][]byte{"text": {}, "bin": nil})
	check(t, root, "text", "")
	check(t, root, "safe", "update")
	if _, err := os.Stat(filepath.Join(root, "bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
func TestRecovery(t *testing.T) {
	s, root := fixture(t)
	ctx := t.Context()
	write(t, root, "x", "old")
	a := snap(t, s, root)
	write(t, root, "x", "new")
	write(t, root, "y", "new")
	b := snap(t, s, root)
	must(t, os.Remove(filepath.Join(root, "y")))
	w, err := s.workspace(ctx, root, Options{})
	must(t, err)
	must(t, w.begin(a, b))
	w.close()
	s, err = Open(s.dir)
	must(t, err)
	write(t, root, "x", "external")
	if err = s.Recover(ctx, root, Options{}); err == nil {
		t.Fatal("external edit overwritten")
	}
	check(t, root, "x", "external")
	write(t, root, "x", "new")
	must(t, s.Recover(ctx, root, Options{}))
	must(t, s.Recover(ctx, root, Options{}))
	if snap(t, s, root) != a {
		t.Fatal("recovery mismatch")
	}
}
func TestLockCancellation(t *testing.T) {
	s, root := fixture(t)
	w, err := s.workspace(t.Context(), root, Options{})
	must(t, err)
	defer w.close()
	other, err := Open(s.dir)
	must(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Millisecond)
	defer cancel()
	if _, err = other.Capture(ctx, root, Options{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
func TestLinkAndProtectedPreflight(t *testing.T) {
	s, root := fixture(t)
	a := snap(t, s, root)
	write(t, root, "a", "first")
	write(t, root, "sub/x", "hello")
	b := snap(t, s, root)
	dst := t.TempDir()
	p := plan(t, s, a, b, a)
	if _, err := s.Apply(t.Context(), dst, p, nil, Options{Exclude: []string{"sub/x"}}); err == nil || snap(t, s, dst) != a {
		t.Fatal("wrote before validation")
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dst, "sub")); err != nil {
		if runtime.GOOS != "windows" {
			t.Skip(err)
		}
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "sub", outside)
		cmd.Dir = dst
		if output, e := cmd.CombinedOutput(); e != nil {
			t.Skipf("link unavailable: %v %s", e, output)
		}
	}
	if _, err := s.Apply(t.Context(), dst, p, nil, Options{}); err == nil {
		t.Fatal("link accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "x")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
func TestMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX execute mode")
	}
	s, root := fixture(t)
	write(t, root, "run", "test")
	a := snap(t, s, root)
	must(t, os.Chmod(filepath.Join(root, "run"), 0755))
	b := snap(t, s, root)
	if a == b || apply(t, s, root, plan(t, s, b, a, b), nil) != a {
		t.Fatal("mode not restored")
	}
}
