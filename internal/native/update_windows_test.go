package native

import (
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestUpdateGrantOnlyForMainDocument(t *testing.T) {
	s := &Shell{
		main: &application.WebviewWindow{}, panel: &application.WebviewWindow{},
		launch: "http://127.0.0.1:4101/#workbench/private",
	}
	if s.updateScript(s.main) != "" || s.AllowUpdate("") {
		t.Fatal("unexpected startup capability")
	}
	s.updateJSON = `{"phase":"available","version":"v2.0.0","percent":0}`
	s.updateKey = "one-off"
	script := s.updateScript(s.main)
	for _, want := range []string{"http://127.0.0.1:4101", "navigator.userActivation.isActive", "document.hasFocus()", "data-qh-update", "qh:update", s.updateJSON, s.updateKey} {
		if !strings.Contains(script, want) {
			t.Fatal("missing bridge check or state", want)
		}
	}
	if strings.Contains(script, "private") || s.updateScript(s.panel) != "" || !s.AllowUpdate(s.updateKey) || s.AllowUpdate("other") {
		t.Fatal("update grant escaped the main document")
	}
	for _, closing := range []bool{false, true} {
		s.exitTicket = "pending"
		s.closing = closing
		called := false
		if s.AllowUpdate(s.updateKey) || s.ExitForUpdate(t.Context(), func() error { called = true; return nil }) == nil || called {
			t.Fatal("update interfered with a pending quit")
		}
	}
}
