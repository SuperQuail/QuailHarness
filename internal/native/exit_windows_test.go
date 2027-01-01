package native

import (
	"slices"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type exitWindowProbe struct {
	application.Window
	minimised, visible, focused, denyFocus bool
	actions                                []string
}

func (w *exitWindowProbe) IsMinimised() bool { return w.minimised }
func (w *exitWindowProbe) IsVisible() bool   { return w.visible }
func (w *exitWindowProbe) IsFocused() bool   { return w.focused }
func (w *exitWindowProbe) UnMinimise() {
	w.actions = append(w.actions, "unminimise")
	w.minimised = false
}
func (w *exitWindowProbe) Show() application.Window {
	w.actions = append(w.actions, "show")
	w.visible = true
	return w
}
func (w *exitWindowProbe) Focus() {
	w.actions = append(w.actions, "focus")
	w.focused = !w.denyFocus
}
func (w *exitWindowProbe) Flash(enabled bool) {
	if enabled {
		w.actions = append(w.actions, "flash")
	}
}

func TestFocusWindow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		window exitWindowProbe
		want   []string
	}{
		{"already active", exitWindowProbe{visible: true, focused: true}, nil},
		{"behind settings", exitWindowProbe{visible: true}, []string{"focus"}},
		{"minimised", exitWindowProbe{minimised: true, visible: true}, []string{"unminimise", "focus"}},
		{"hidden", exitWindowProbe{}, []string{"show", "focus"}},
		{"activation refused", exitWindowProbe{visible: true, denyFocus: true}, []string{"focus", "flash"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			focusWindow(&tc.window)
			if !slices.Equal(tc.window.actions, tc.want) {
				t.Fatalf("actions = %v, want %v", tc.window.actions, tc.want)
			}
		})
	}
}

func TestExitDecisionsAreScopedAndSingleUse(t *testing.T) {
	s := &Shell{exitTicket: "main-request"}
	for _, pair := range [][2]string{
		{"", "confirm"},
		{"unknown", "confirm"},
		{"main-request", "saved"},
		{"main-request", "wrong"},
	} {
		if _, err := s.ExitDecision(t.Context(), pair[0], pair[1]); err != ErrInvalid {
			t.Fatal("invalid main decision accepted")
		}
	}
	if ok, err := s.ExitDecision(t.Context(), "main-request", "cancel"); err != nil || !ok || s.closing {
		t.Fatal("cancel failed", err)
	}
	if _, err := s.ExitDecision(t.Context(), "main-request", "confirm"); err != ErrInvalid {
		t.Fatal("cancelled request replayed")
	}
	s.closing, s.saveTicket, s.saveReply = true, "panel-request", make(chan bool, 1)
	if _, err := s.ExitDecision(t.Context(), "panel-request", "confirm"); err != ErrInvalid {
		t.Fatal("settings response confirmed main exit")
	}
	if ok, err := s.ExitDecision(t.Context(), "panel-request", "blocked"); err != nil || !ok || len(s.saveReply) != 1 || <-s.saveReply {
		t.Fatal("settings failed to block exit", err)
	}
	if _, err := s.ExitDecision(t.Context(), "panel-request", "saved"); err != ErrInvalid {
		t.Fatal("settings request replayed")
	}
}
