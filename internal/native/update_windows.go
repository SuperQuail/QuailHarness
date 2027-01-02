package native

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/superquail/quailharness/internal/desktop/update"
)

// PublishUpdate uses the same document-ready bridge as the window controls.
// Retain the latest snapshot so reloading the main window needs no HTTP poll.
func (s *Shell) PublishUpdate(status update.Status) {
	data, _ := json.Marshal(status)
	s.mu.Lock()
	s.updateJSON = string(data)
	s.updateKey = ""
	if status.Phase == "available" || status.Phase == "retry" {
		s.updateKey = rand.Text()
	}
	main := s.main
	s.mu.Unlock()
	if script := s.updateScript(main); script != "" {
		main.ExecJS(script)
	}
}

func (s *Shell) updateScript(w application.Window) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	origin, _, ok := strings.Cut(s.launch, "/#")
	if !ok || s.main == nil || w != s.main || s.closing || s.updateJSON == "" {
		return ""
	}
	return `if (location.origin === ` + quote(origin) + ` && location.hash.endsWith('/native')) {
		window.qhUpdateKey = () => document.hasFocus() && navigator.userActivation.isActive ? ` + quote(s.updateKey) + ` : "";
		document.documentElement.setAttribute('data-qh-update', JSON.stringify(` + s.updateJSON + `));
		window.dispatchEvent(new Event('qh:update'));
	}`
}

func (s *Shell) AllowUpdate(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closing && s.exitTicket == "" && key != "" && subtle.ConstantTimeCompare([]byte(s.updateKey), []byte(key)) == 1
}

// The update click authorizes restart. Save both documents using normal
// one-time close tickets, without turning an unrelated quit into an install.
func (s *Shell) ExitForUpdate(ctx context.Context, launch func() error) error {
	s.mu.Lock()
	if s.closing || s.exitTicket != "" || s.main == nil || ctx.Err() != nil {
		s.mu.Unlock()
		return ErrInvalid
	}
	s.closing = true
	main := s.main
	s.mu.Unlock()
	if !s.flushWindow(ctx, main, "update-"+rand.Text()) || !s.flushPanel(ctx) || ctx.Err() != nil || launch() != nil {
		s.mu.Lock()
		s.closing = false
		s.mu.Unlock()
		return ErrInvalid
	}
	s.Stop()
	return nil
}
