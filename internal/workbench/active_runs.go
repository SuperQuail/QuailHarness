package workbench

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// One host worker covers admitted runs even if the browser disconnects. It
// never enumerates the catalog or creates an engine. The client separately
// revalidates visible pages for external changes to idle sessions.
type runMonitor struct {
	pending sync.Map // target -> app.Run, the last committed observation
	wake    chan struct{}
}

func activeRun(r app.Run) bool {
	switch r.State {
	case "Succeeded", "Partial", "Failed", "Cancelled", "Unknown":
		return false
	}
	return r.ID != ""
}

func (h *host) trackRun(workspaceID string, r app.Run) {
	if h.boot == nil || r.SessionID == "" || r.ID != "" && !activeRun(r) {
		return
	}
	if _, ok := h.online.Load(workspaceID); !ok {
		return
	}
	m := &h.boot.runs
	key := target{workspaceID, r.SessionID}
	// An explicit mutation without a returned status needs a fresh lookup.
	// A display read must not swallow a change still owed to another window.
	if r.ID == "" {
		m.pending.Store(key, r)
	} else if _, exists := m.pending.LoadOrStore(key, r); exists {
		return
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (h *host) botChanged(workspaceID, sessionID string) {
	h.publish(stateChange{kind: "bot.changed"})
	if workspaceID != "" && sessionID != "" {
		h.publish(stateChange{kind: "session.updated", workspaceID: workspaceID, sessionID: sessionID})
		h.trackRun(workspaceID, app.Run{SessionID: sessionID})
	}
}

func (h *host) monitorRuns() {
	m := &h.boot.runs
	const interval = 2 * time.Second
	var tick <-chan time.Time
	timer := time.NewTimer(interval)
	timer.Stop()
	defer timer.Stop()
	for {
		select {
		case <-h.life.Done():
			return
		case <-m.wake:
			if tick == nil {
				timer.Reset(interval)
				tick = timer.C
			}
		case <-tick:
			if h.checkRuns(h.life) {
				timer.Reset(interval)
			} else {
				tick = nil
			}
		}
	}
}

func (h *host) checkRuns(ctx context.Context) bool {
	m := &h.boot.runs
	pending := false
	m.pending.Range(func(key, value any) bool {
		if ctx.Err() != nil {
			return false
		}
		t, prev := key.(target), value.(app.Run)
		engine, ok := h.online.Load(t.WorkspaceID)
		if !ok {
			m.pending.CompareAndDelete(t, prev)
			return true
		}
		r, err := engine.(*app.Engine).LatestRunForSession(ctx, t.SessionID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			// Never infer deletion or success from a failed read. The next
			// successful foreground snapshot can enroll this target again.
			m.pending.CompareAndDelete(t, prev)
			return true
		}
		if activeRun(r) {
			pending = true
			if !m.pending.CompareAndSwap(t, prev, r) {
				return true
			}
		} else if !m.pending.CompareAndDelete(t, prev) {
			return true
		}
		if r != prev {
			// A subscriber has the two inline values already. Suppress only
			// a proven cursor-only change, never an intervening body update,
			// approval, control version or terminal transition.
			prior := prev
			prior.Cursor = r.Cursor
			if prior == r && r.Cursor > prev.Cursor {
				if only, err := engine.(*app.Engine).RunUpdatesOnly(ctx, r.ID, prev.Cursor, r.Cursor); err == nil && only {
					return true
				}
			}
			kind := "run.changed"
			if prev.ApprovalID != r.ApprovalID {
				kind = "approval.changed"
			}
			h.publish(stateChange{kind: kind, workspaceID: t.WorkspaceID, sessionID: t.SessionID})
		}
		return true
	})
	return pending
}
