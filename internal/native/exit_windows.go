package native

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// The document can receive a native event before React attaches its listener.
// Store only the short-lived ticket. No secret or setting is sent between pages.
func closeRequestScript(ticket string) string {
	return "document.documentElement.setAttribute('data-qh-close'," + quote(ticket) + ");window.dispatchEvent(new Event('qh:close'))"
}

// A relaunch or taskbar close can target a window behind Settings.
// Restore only a minimised window, preserving maximisation and snap layout.
func focusWindow(w application.Window) {
	if w.IsMinimised() {
		w.UnMinimise()
	}
	if !w.IsVisible() {
		w.Show()
	}
	if !w.IsFocused() {
		w.Focus()
		if !w.IsFocused() {
			// Windows can decline foreground activation. Request attention
			// on the taskbar until the user brings the window to the front.
			w.Flash(true)
		}
	}
}

func (s *Shell) requestQuit(from *application.WebviewWindow) {
	s.mu.Lock()
	if s.closing || from == nil || from != s.main {
		s.mu.Unlock()
		return
	}
	if s.exitTicket == "" {
		s.exitTicket = rand.Text()
	}
	ticket := s.exitTicket
	s.mu.Unlock()
	// Repeated close gestures surface the same pending dialog. Never hold
	// the shell lock while waiting for the native message loop.
	application.InvokeSync(func() {
		s.mu.Lock()
		pending := !s.closing && s.exitTicket == ticket && s.main == from
		s.mu.Unlock()
		if !pending {
			return
		}
		focusWindow(from)
		// ExecJS queues the request until the first document is ready.
		from.ExecJS(closeRequestScript(ticket))
	})
}

// ExitDecision consumes a main-window confirmation exactly once. A visible
// settings window must separately acknowledge that its drafts are safe.
func (s *Shell) ExitDecision(ctx context.Context, ticket, decision string) (bool, error) {
	s.mu.Lock()
	if ticket != "" && ticket == s.saveTicket && (decision == "saved" || decision == "blocked") {
		s.saveTicket = ""
		s.saveReply <- decision == "saved"
		s.mu.Unlock()
		return true, nil
	}
	if s.closing || ticket == "" || ticket != s.exitTicket || (decision != "confirm" && decision != "cancel") {
		s.mu.Unlock()
		return false, ErrInvalid
	}
	s.exitTicket = ""
	s.closing = decision == "confirm"
	s.mu.Unlock()
	if decision == "cancel" {
		return true, nil
	}
	if !s.flushPanel(ctx) {
		s.mu.Lock()
		s.closing = false
		s.mu.Unlock()
		return false, nil
	}
	s.Stop()
	return true, nil
}

func (s *Shell) flushPanel(ctx context.Context) bool {
	// Wait for an in-flight OpenSettings before deciding whether a save is needed.
	s.panelLock.Lock()
	panel := s.settingsWindow()
	s.panelLock.Unlock()
	if panel == nil || !panel.IsVisible() {
		return true
	}
	return s.flushWindow(ctx, panel, rand.Text())
}

func (s *Shell) flushWindow(ctx context.Context, panel *application.WebviewWindow, ticket string) bool {
	reply := make(chan bool, 1)
	s.mu.Lock()
	s.saveTicket, s.saveReply = ticket, reply
	s.mu.Unlock()
	panel.ExecJS(closeRequestScript(ticket))
	var saved bool
	select {
	case saved = <-reply:
	case <-ctx.Done():
	case <-time.After(15 * time.Second):
	}
	s.mu.Lock()
	s.saveTicket, s.saveReply = "", nil
	s.mu.Unlock()
	if !saved {
		focusWindow(panel)
	}
	return saved
}
