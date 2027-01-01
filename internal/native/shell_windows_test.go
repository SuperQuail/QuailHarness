package native

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type windowProbe struct {
	application.Window
	maximized bool
	scripts   []string
}

func (w *windowProbe) IsMaximised() bool    { return w.maximized }
func (w *windowProbe) ExecJS(script string) { w.scripts = append(w.scripts, script) }

func TestMaximizedStateFollowsEachWindowAndReload(t *testing.T) {
	main, panel := &windowProbe{}, &windowProbe{}
	updateMain, updatePanel := trackMaximized(main), trackMaximized(panel)
	updateMain(true)
	main.maximized = true
	updateMain(false)
	updatePanel(true)
	updateMain(true)
	main.maximized = false
	updateMain(false)
	updateMain(false)
	check := func(w *windowProbe, want ...string) {
		t.Helper()
		if len(w.scripts) != len(want) {
			t.Fatal(w.scripts)
		}
		for i, state := range want {
			if !strings.Contains(w.scripts[i], "'data-qh-maximized',"+state+")") || !strings.Contains(w.scripts[i], "'qh:maximized'") {
				t.Fatal(w.scripts[i])
			}
		}
	}
	check(main, "false", "true", "true", "false")
	check(panel, "false")
}

func TestWindowsUserAgentUsesSharedNativeBrowserArgument(t *testing.T) {
	cfg := Config{ProfileDir: filepath.Join(t.TempDir(), "profile")}
	winOpts := windowsOptions(cfg)
	if len(winOpts.AdditionalBrowserArgs) != 1 || winOpts.AdditionalBrowserArgs[0] != "--user-agent=QuailHarness" {
		t.Fatalf("AdditionalBrowserArgs = %q, want only exact QuailHarness UA", winOpts.AdditionalBrowserArgs)
	}
	if winOpts.WebviewUserDataPath != cfg.ProfileDir {
		t.Fatalf("WebviewUserDataPath = %q, want shared profile %q", winOpts.WebviewUserDataPath, cfg.ProfileDir)
	}

	mainURL, settingsURL, err := Entry("http://127.0.0.1:43123/#workbench/test-token", "general")
	if err != nil {
		t.Fatal(err)
	}
	s := &Shell{cfg: cfg}
	mainOpts := s.window(mainURL, 1280, 860)
	settingsOpts := s.window(settingsURL, 960, 645)
	if mainOpts.URL != mainURL || settingsOpts.URL != settingsURL {
		t.Fatalf("unexpected window URLs: %q, %q", mainOpts.URL, settingsOpts.URL)
	}
}

func TestProfileDoesNotPopulateState(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "state")
	profile, err := profilePath(data, "")
	if err != nil || profile != data+".webview2" {
		t.Fatal("expected sibling profile")
	}
	for _, bad := range []string{data, filepath.Join(root, "STATE", "webview2")} {
		if _, err := profilePath(data, bad); err != ErrInvalid {
			t.Fatal("accepted a profile inside host state")
		}
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("profile resolution touched host state")
	}
}
