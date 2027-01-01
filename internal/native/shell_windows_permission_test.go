package native

import (
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestMicrophoneGrantOnlyForCurrentMainDocument(t *testing.T) {
	s := &Shell{
		main: &application.WebviewWindow{}, panel: &application.WebviewWindow{},
		launch: "http://127.0.0.1:4101/#workbench/secret-token",
	}
	if s.microphoneScript(s.panel) != "" || s.micKey != "" {
		t.Fatal("settings window received microphone access")
	}
	js := s.microphoneScript(s.main)
	first := s.micKey
	if first == "" || !strings.Contains(js, first) || strings.Contains(js, "secret-token") ||
		!strings.Contains(js, "http://127.0.0.1:4101") || !strings.Contains(js, "navigator.userActivation.isActive") {
		t.Fatal("missing main window or user activation check")
	}
	foreground := false
	inFront := func(w *application.WebviewWindow) bool { return w == s.main && foreground }
	if s.capturePermission(first, inFront) != nil {
		t.Fatal("background window could start a new recording")
	}
	foreground = true
	allowed := s.capturePermission(first, inFront)
	if allowed == nil || !allowed() {
		t.Fatal("foreground main document could not start recording")
	}
	foreground = false
	if !allowed() || s.capturePermission(first, inFront) != nil {
		t.Fatal("changing focus should preserve only the already authorized recording")
	}
	s.exitTicket = "pending"
	if allowed() {
		t.Fatal("capture must stop on exit request")
	}
	s.exitTicket = ""
	if s.microphoneScript(s.main) == "" || first == s.micKey || allowed() {
		t.Fatal("reload did not revoke the original capture key")
	}
	for _, rejected := range []string{first, "", "secret-token"} {
		if err := s.CaptureAudio(t.Context(), rejected, nil); err != ErrInvalid {
			t.Fatal("accepted invalid capability")
		}
	}
	s.closing = true
	if s.microphoneScript(s.main) != "" {
		t.Fatal("closing document received access")
	}
}

// Both windows deny browser capture. Native capture has a separate gate.
func TestWindowsDenyWebviewPermissions(t *testing.T) {
	permissions := (&Shell{}).window("http://127.0.0.1/", 1200, 800).Permissions
	if len(permissions) == 0 {
		t.Fatal("empty policy would let the backend allow every permission")
	}
	for kind, got := range permissions {
		if got != application.PermissionDeny {
			t.Errorf("%v = %v, want denied", kind, got)
		}
	}
	for _, kind := range []application.PermissionType{
		application.PermissionMicrophone,
		application.PermissionCamera,
		application.PermissionGeolocation,
		application.PermissionNotifications,
		application.PermissionClipboardRead,
	} {
		if _, ok := permissions[kind]; !ok {
			t.Errorf("%v is unset, which falls through to the default prompt", kind)
		}
	}
}
