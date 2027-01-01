package checkpoint

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestExclusiveFileOnlySkipsAutomaticCapture(t *testing.T) {
	s, dir := fixture(t)
	write(t, dir, "busy", "original")
	before := snap(t, s, dir)
	name, err := windows.UTF16PtrFromString(filepath.Join(dir, "busy"))
	must(t, err)
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	must(t, err)
	defer windows.CloseHandle(h)
	if _, err := s.Capture(t.Context(), dir, Options{}); !fileLocked(err) {
		t.Fatal("manual capture should report the sharing violation", err)
	}
	for _, c := range []*Cache{nil, {}} {
		opts := Options{AutoLimit: MaxFileBytes, Skipped: make(map[string]bool), Cache: c}
		partial, err := s.Capture(t.Context(), dir, opts)
		must(t, err)
		if partial.ID == before || !opts.Skipped["busy"] {
			t.Fatal("missing coverage marker")
		}
		changes, err := s.Changes(t.Context(), before, partial.ID)
		must(t, err)
		if len(changes) != 0 {
			t.Fatal("locked file reported as changed", changes)
		}
		if err := s.Materialize(t.Context(), partial.ID, t.TempDir()); err == nil {
			t.Fatal("copied a partial snapshot")
		}
	}
}
