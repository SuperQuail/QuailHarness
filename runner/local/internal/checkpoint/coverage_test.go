package checkpoint

import (
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestConcurrentAutomaticObservation(t *testing.T) {
	s, root := fixture(t)
	for i := range 64 {
		// Repeated content forces concurrent publication of the same blob.
		write(t, root, "src/file-"+strconv.Itoa(i), "same")
	}
	write(t, root, ".env", "private")
	write(t, root, "excluded/file", "excluded")
	write(t, root, "ignored/file", "ignored")
	write(t, root, "large", strings.Repeat("x", 2<<20))
	write(t, root, "skip", strings.Repeat("s", (2<<20)+1))
	cache := &Cache{}
	observe := func(c *Cache) (Snapshot, map[string]bool) {
		t.Helper()
		opts := Options{Cache: c, AutoLimit: 2 << 20, Skipped: map[string]bool{}, Exclude: []string{"excluded"}, Ignored: map[string]bool{"ignored": true}}
		snap, err := s.Capture(t.Context(), root, opts)
		must(t, err)
		return snap, opts.Skipped
	}
	first, skipped := observe(cache)
	want, wantSkipped := observe(nil)
	if first != want || !maps.Equal(skipped, wantSkipped) || len(skipped) != 1 || !skipped["skip"] {
		t.Fatalf("automatic scan differs from serial capture: %v %v %v %v", first, want, skipped, wantSkipped)
	}
	// A worker error must cancel the walk and abandon the incomplete cache.
	bad := "corrupt test object"
	write(t, root, "src/bad", bad)
	write(t, s.dir, "blob-"+digest([]byte(bad)), "wrong size")
	if _, err := s.Capture(t.Context(), root, Options{Cache: cache, AutoLimit: MaxFileBytes}); err == nil {
		t.Fatal("ignored malformed object")
	}
	if cache.next != nil {
		t.Fatal("unfinished cache generation")
	}
	must(t, os.Remove(filepath.Join(root, "src", "bad")))
	write(t, root, "src/file-17", "changed")
	actual, _ := observe(cache)
	want, _ = observe(nil)
	if actual == first || actual != want {
		t.Fatalf("capture after failed scan: %v want %v", actual, want)
	}
}

func TestOmittedEntryDoesNotMeanDeleted(t *testing.T) {
	s, root := fixture(t)
	ctx := t.Context()
	opts := Options{AutoLimit: 4, Skipped: map[string]bool{}, Cache: &Cache{}}
	write(t, root, "x", "a")
	write(t, root, "dir/file", "ok")
	first, err := s.Capture(ctx, root, opts)
	must(t, err)
	write(t, root, "x", "large")
	opts.Ignored = map[string]bool{"dir": true}
	second, err := s.Capture(ctx, root, opts)
	must(t, err)
	if first == second || len(opts.Skipped) != 1 || !opts.Skipped["x"] {
		t.Fatalf("coverage not recorded: %v %v %v", first, second, opts.Skipped)
	}
	for _, pair := range [][2]string{{first.ID, second.ID}, {second.ID, first.ID}} {
		d, err := s.Changes(ctx, pair[0], pair[1])
		must(t, err)
		if len(d) != 0 {
			t.Fatal("coverage transition recorded as edit", d)
		}
		if v, err := s.Apply(ctx, root, plan(t, s, pair[0], pair[1], second.ID), nil, opts); err != nil || v != second {
			t.Fatal(v, err)
		}
	}
	check(t, root, "x", "large")
	check(t, root, "dir/file", "ok")
	write(t, root, "x", "b")
	another := snap(t, s, root)
	if _, err := s.Plan(ctx, first.ID, another, second.ID); err == nil {
		t.Fatal("planned writes over a skipped path")
	}
	write(t, root, "x", "a")
	write(t, root, "dir/file", "changed")
	another = snap(t, s, root)
	if _, err := s.Plan(ctx, first.ID, another, second.ID); err == nil {
		t.Fatal("planned writes inside ignored directory")
	}
}

func TestObservationCacheRechecksIdentityAndChangeTime(t *testing.T) {
	s, root := fixture(t)
	c := &Cache{}
	w, err := s.workspace(t.Context(), root, Options{AutoLimit: MaxFileBytes, Cache: c})
	must(t, err)
	defer w.close()
	file := filepath.Join(root, "file")
	write(t, root, "file", "old")
	original, err := os.Stat(file)
	must(t, err)
	observe := func() string {
		t.Helper()
		c.begin()
		// Treat the fixture as old enough for the fast path without sleeping.
		c.cutoff = time.Now().Add(time.Minute).UnixNano()
		e, err := w.inspect("file", true)
		c.end(err)
		must(t, err)
		return e.Hash
	}
	first := observe()
	if first != digest([]byte("old")) || observe() != first {
		t.Fatal("unstable observation")
	}
	if _, ok := c.last["file"]; !ok {
		t.Skip("filesystem has no change timestamp")
	}
	must(t, os.Remove(filepath.Join(s.dir, "blob-"+first)))
	if observe() != first {
		t.Fatal("missing blob changed the result")
	}
	check(t, s.dir, "blob-"+first, "old")
	write(t, root, "file", "new")
	must(t, os.Chtimes(file, original.ModTime(), original.ModTime()))
	if hash := observe(); hash != digest([]byte("new")) {
		t.Fatal("missed same-size edit with restored timestamp")
	}
	must(t, os.Rename(file, file+".saved"))
	write(t, root, "file", "two")
	must(t, os.Chtimes(file, original.ModTime(), original.ModTime()))
	if hash := observe(); hash != digest([]byte("two")) {
		t.Fatal("missed replacement")
	}
}
