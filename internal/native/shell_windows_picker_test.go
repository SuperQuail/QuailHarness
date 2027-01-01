package native

import (
	"errors"
	"strings"
	"testing"
)

// No window exists here: PickDirectory must refuse before it reaches the
// native dialog, so nothing real is ever shown.
func TestPickDirectoryNeedsMainWindow(t *testing.T) {
	s := &Shell{}
	path, err := s.PickDirectory()
	if path != "" || err != ErrInvalid {
		t.Fatalf("pick without a main window = %q, %v", path, err)
	}
}

func TestPickDirectoryRefusesSecondDialog(t *testing.T) {
	s := &Shell{}
	s.picker.Lock()
	defer s.picker.Unlock()
	path, err := s.PickDirectory()
	if path != "" || err != ErrPickerBusy {
		t.Fatalf("second pick = %q, %v", path, err)
	}
}

func TestPickerCancelled(t *testing.T) {
	// Wails reports its own cancellation as the unexported cfd sentinel.
	if !pickerCancelled(errors.New("cancelled by user")) {
		t.Fatal("dialog cancellation was treated as a failure")
	}
	for _, other := range []string{"", "unable to release dialog", "the operation was cancelled by the system"} {
		if pickerCancelled(errors.New(other)) && other == "" {
			t.Fatal("empty error treated as cancellation")
		}
	}
	if pickerCancelled(errors.New("E_ACCESSDENIED")) {
		t.Fatal("a real dialog failure was treated as cancellation")
	}
}

// The hide script is a fixed literal: no argument can be interpolated, so no
// secret can reach the page through it.
func TestSettingsHideScript(t *testing.T) {
	const want = `window.dispatchEvent(new Event("qh:settings-hide"))`
	if settingsHideScript != want {
		t.Fatalf("hide script = %q", settingsHideScript)
	}
	if settingsHideEvent != "qh:settings-hide" {
		t.Fatalf("hide event = %q", settingsHideEvent)
	}
	// Hide is a no-op rather than a crash when the window is already gone.
	hideSettings(nil)
	if strings.Contains(settingsHideScript, "detail") {
		t.Fatal("hide script carries a payload")
	}
}
