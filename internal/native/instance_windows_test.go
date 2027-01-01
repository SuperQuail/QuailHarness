package native

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/w32"
	"golang.org/x/sys/windows"
)

func TestDesktopInstanceScopeAndRelease(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "private-state")
	first, err := claimDesktop(data)
	if err != nil {
		t.Fatal(err)
	}
	s := &Shell{instance: first}
	defer s.ReleaseInstance()
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) || strings.Contains(strings.ToLower(first.class), "private-state") {
		t.Fatal("instance discovery touched or disclosed the state path")
	}
	other, err := claimDesktop(filepath.Join(base, "other"))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(other.ready)
	if first.class == other.class {
		t.Fatal("independent data directories shared an instance")
	}
	checkReady := func(want uint32) {
		t.Helper()
		status, err := windows.WaitForSingleObject(first.ready, 0)
		if err != nil || status != want {
			t.Fatalf("window readiness = %d, %v, want %d", status, err, want)
		}
	}
	s.handleActivation(0, w32.WM_SHOWWINDOW, 0, 0)
	checkReady(uint32(windows.WAIT_TIMEOUT))
	if err := first.activate(0); err != nil {
		t.Fatal("a slow startup must not trigger a second startup error", err)
	}
	if _, handled := s.handleActivation(0, w32.WM_SHOWWINDOW, 1, 0); handled {
		t.Fatal("intercepted normal Wails window handling")
	}
	checkReady(windows.WAIT_OBJECT_0)
	checkReady(windows.WAIT_OBJECT_0)
	// No native window exists in this test. A duplicate cannot claim success
	// or become a second owner just because the first window is unavailable.
	alias := strings.ToUpper(data) + `\.`
	if dup, err := claimDesktop(alias); dup != nil || !errors.Is(err, ErrInvalid) {
		t.Fatal("duplicate without a window", dup, err)
	}
	s.ReleaseInstance()
	reopened, err := claimDesktop(alias)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(reopened.ready)
	if reopened.class != first.class {
		t.Fatal("equivalent paths did not resolve to the same instance")
	}
}
