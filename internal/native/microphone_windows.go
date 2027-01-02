package native

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

// Both windows share the workbench bearer token. Issue a separate capability
// to the main document only, rotating it on reload. Keep it out of the URL,
// persistent storage, and the settings and browser clients.
func (s *Shell) microphoneScript(w application.Window) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	origin, _, ok := strings.Cut(s.launch, "/#")
	if !ok || s.closing || s.main == nil || w != s.main {
		return ""
	}
	s.micKey = rand.Text()
	return `if (location.origin === ` + quote(origin) + ` && location.hash.endsWith('/native')) {
		window.qhMicrophoneKey = () => document.hasFocus() && navigator.userActivation.isActive ? ` + quote(s.micKey) + ` : "";
	}`
}

// CaptureAudio runs on the requesting connection, never on the UI thread.
// A user must start capture in the foreground. Once started, it belongs to
// the same main document even when the user switches to another window.
func (s *Shell) CaptureAudio(ctx context.Context, key string, write func([]byte) error) error {
	if ctx.Err() != nil || !s.microphone.TryLock() {
		return ErrInvalid
	}
	defer s.microphone.Unlock()
	allowed := s.capturePermission(key, func(main *application.WebviewWindow) bool {
		hwnd := w32.HWND(uintptr(main.NativeWindow()))
		return hwnd != 0 && w32.GetForegroundWindow() == hwnd
	})
	if allowed == nil || !allowed() {
		return ErrInvalid
	}
	return capturePCM(ctx, allowed, write)
}

// Check focus once at admission. WASAPI polls only the document's lifetime.
func (s *Shell) capturePermission(key string, foreground func(*application.WebviewWindow) bool) func() bool {
	s.mu.Lock()
	main := s.main
	authorized := main != nil && key != "" && subtle.ConstantTimeCompare([]byte(s.micKey), []byte(key)) == 1
	s.mu.Unlock()
	if !authorized || !foreground(main) {
		return nil
	}
	return func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.closing && s.exitTicket == "" && s.main == main && s.micKey == key
	}
}
