package checkpoint

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestProcessLock(t *testing.T) {
	if dir := os.Getenv("QH_TEST_CHECKPOINT_CHILD_DIR"); dir != "" {
		s, err := Open(dir)
		must(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err = s.Capture(ctx, os.Getenv("QH_TEST_CHECKPOINT_CHILD_ROOT"), Options{})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		return
	}
	s, root := fixture(t)
	w, err := s.workspace(t.Context(), root, Options{})
	must(t, err)
	defer w.close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProcessLock$")
	cmd.Env = append(os.Environ(), "QH_TEST_CHECKPOINT_CHILD_DIR="+s.dir, "QH_TEST_CHECKPOINT_CHILD_ROOT="+root)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
}

// Trigger cancellation only after a real workspace write, without timing assumptions.
type cancelAfterWrite struct {
	context.Context
	filename string
}

func (c cancelAfterWrite) Err() error {
	if _, err := os.Stat(c.filename); err == nil {
		return context.Canceled
	}
	return c.Context.Err()
}
func TestFailureCompensates(t *testing.T) {
	s, root := fixture(t)
	a := snap(t, s, root)
	write(t, root, "a", "first")
	write(t, root, "b", "last")
	b := snap(t, s, root)
	dst := t.TempDir()
	p := plan(t, s, a, b, a)
	ctx := cancelAfterWrite{t.Context(), filepath.Join(dst, "a")}
	_, err := s.Apply(ctx, dst, p, nil, Options{})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if snap(t, s, dst) != a {
		t.Fatal("partial write not compensated")
	}
	apply(t, s, dst, p, nil)
}
func TestDeleteEditAndConcurrentDescendant(t *testing.T) {
	s, root := fixture(t)
	a := snap(t, s, root)
	write(t, root, "x", "original")
	b := snap(t, s, root)
	write(t, root, "x", "changed")
	c := snap(t, s, root)
	must(t, os.Remove(filepath.Join(root, "x")))
	p := plan(t, s, b, c, a)
	if len(p.Conflicts) != 1 {
		t.Fatal(p)
	}
	apply(t, s, root, p, map[string][]byte{"x": []byte("restored")})
	check(t, root, "x", "restored")
	first := snap(t, s, root)
	write(t, root, "dir/sub/x", "original")
	second := snap(t, s, root)
	write(t, root, "dir/sub/keep", "external")
	third := snap(t, s, root)
	apply(t, s, root, plan(t, s, second, first, third), nil)
	check(t, root, "dir/sub/keep", "external")
}
func TestCorruptTargetPreflight(t *testing.T) {
	s, root := fixture(t)
	a := snap(t, s, root)
	write(t, root, "a", "first")
	write(t, root, "z", "last")
	b := snap(t, s, root)
	dst := t.TempDir()
	p := plan(t, s, a, b, a)
	write(t, s.dir, "blob-"+digest([]byte("last")), "evil")
	if _, err := s.Apply(t.Context(), dst, p, nil, Options{}); err == nil || snap(t, s, dst) != a {
		t.Fatal("corrupt target applied")
	}
}
func TestJournalIntegrity(t *testing.T) {
	s, root := fixture(t)
	w, err := s.workspace(t.Context(), root, Options{})
	must(t, err)
	w.close()
	write(t, s.dir, w.journal, "damaged")
	if err = s.Recover(t.Context(), root, Options{}); err == nil {
		t.Fatal("accepted damaged journal")
	}
	check(t, s.dir, w.journal, "damaged")
}
