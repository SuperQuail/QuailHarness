package workbench

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// The preview decides whether a selection needs explicit permission to stop work.
type deleteMode uint8

const (
	stopWork deleteMode = 1 << iota
	discardUnconfirmed
	runningWork
)

func (m deleteMode) decision() string {
	if m&runningWork != 0 {
		return "stop_and_delete"
	}
	if m != 0 {
		return "delete_selected"
	}
	return ""
}

type batch struct {
	mu       sync.Mutex
	tokens   map[string]string
	allowed  map[target]deleteMode
	selected map[target]bool
	expires  time.Time
	result   object
}

func group(ts []target) (map[string][]string, error) {
	if len(ts) == 0 || len(ts) > 2048 {
		return nil, core.ErrInvalid
	}
	out := map[string][]string{}
	seen := map[target]bool{}
	for _, t := range ts {
		if t.WorkspaceID == "" || t.SessionID == "" || seen[t] {
			return nil, core.ErrInvalid
		}
		seen[t] = true
		out[t.WorkspaceID] = append(out[t.WorkspaceID], t.SessionID)
	}
	return out, nil
}

// A workspace database may contain project-scoped Bot sessions and unrelated
// scopes. Recheck visibility at preview and again at confirmation. Missing
// records remain subject to the App ticket's incarnation and replay rules.
func (h *host) checkDeleteSessions(ctx context.Context, e *app.Engine, workspaceID string, ids []string) error {
	for _, id := range ids {
		_, err := h.activitySession(ctx, e, request{WorkspaceID: workspaceID, SessionID: id})
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
	}
	return nil
}

func (h *host) preview(ctx context.Context, ts []target) (object, error) {
	groups, err := group(ts)
	if err != nil {
		return nil, err
	}
	b := &batch{tokens: map[string]string{}, allowed: map[target]deleteMode{}, expires: time.Now().Add(10 * time.Minute)}
	out := []object{}
	for id, ids := range groups {
		e, err := h.engine(ctx, id)
		if err != nil {
			for _, s := range ids {
				out = append(out, object{"workspaceID": id, "sessionID": s, "title": "", "eligible": false, "running": false, "reason": "unavailable"})
			}
			continue
		}
		p, err := e.PreviewDelete(ctx, ids)
		if err != nil {
			return nil, err
		}
		b.tokens[id] = p.Token
		for _, i := range p.Items {
			// Check the scope captured by the ticket, not an earlier display
			// handle that may already have been replaced under the same ID.
			if i.Reason != "missing" && i.Scope != id {
				if err := h.checkDispatch(ctx, id, app.SessionInfo{ID: i.ID, Scope: i.Scope}, app.Run{}); err != nil {
					return nil, err
				}
			}
			var mode deleteMode
			if i.CanStop {
				mode |= stopWork
			}
			if i.CanDiscard {
				mode |= discardUnconfirmed
			}
			if i.Eligible || mode != 0 {
				if i.Running {
					mode |= runningWork
				}
				b.allowed[target{id, i.ID}] = mode
			}
			out = append(out, object{
				"workspaceID": id, "sessionID": i.ID, "title": i.Title, "reason": i.Reason,
				"eligible": i.Eligible, "running": i.Running, "canStop": i.CanStop, "canDiscard": i.CanDiscard, "version": i.Version,
			})
		}
	}
	h.tickets.Range(func(k, v any) bool {
		if time.Now().After(v.(*batch).expires) {
			h.tickets.Delete(k)
		}
		return true
	})
	token := rand.Text()
	h.tickets.Store(token, b)
	return object{"token": token, "items": out}, nil
}
func (h *host) confirm(ctx context.Context, q request) (object, error) {
	v, ok := h.tickets.Load(q.Token)
	if !ok {
		return nil, core.ErrDenied
	}
	b := v.(*batch)
	b.mu.Lock()
	defer b.mu.Unlock()
	groups, err := group(q.Targets)
	if err != nil {
		return nil, err
	}
	if time.Now().After(b.expires) {
		return nil, core.ErrDenied
	}
	selection := map[target]bool{}
	// Validate the entire selection before stopping anything. Derive the mode
	// for each workspace from its own preview, never from a client-supplied flag.
	modes := map[string]deleteMode{}
	var required deleteMode
	for _, t := range q.Targets {
		mode, ok := b.allowed[t]
		if !ok {
			return nil, core.ErrDenied
		}
		modes[t.WorkspaceID] |= mode &^ runningWork
		required |= mode
		selection[t] = true
	}
	if q.Decision != required.decision() {
		return nil, core.ErrDenied
	}
	if b.selected != nil && !maps.Equal(b.selected, selection) {
		return nil, core.ErrConflict
	}
	b.selected = selection
	if b.result != nil {
		return b.result, nil
	}
	engines := make(map[string]*app.Engine, len(groups))
	for id, ids := range groups {
		e, err := h.engine(ctx, id)
		if err != nil {
			continue
		}
		if err := h.checkDeleteSessions(ctx, e, id, ids); err != nil {
			return nil, err
		}
		engines[id] = e
	}
	removed := []target{}
	skipped := []object{}
	for id, ids := range groups {
		e := engines[id]
		if e == nil {
			for _, sid := range ids {
				skipped = append(skipped, object{"workspaceID": id, "sessionID": sid, "reason": "unavailable"})
			}
			continue
		}
		var r app.DeleteResult
		switch mode := modes[id]; mode {
		case stopWork, stopWork | discardUnconfirmed:
			r, err = e.ConfirmDeleteStopping(ctx, b.tokens[id], ids, mode&discardUnconfirmed != 0)
		case discardUnconfirmed:
			r, err = e.ConfirmDeleteIncludingUnconfirmed(ctx, b.tokens[id], ids)
		default:
			r, err = e.ConfirmDelete(ctx, b.tokens[id], ids)
		}
		if err != nil {
			return nil, err
		}
		for _, sid := range r.Deleted {
			removed = append(removed, target{id, sid})
			h.publish(stateChange{kind: "session.deleted", workspaceID: id, sessionID: sid})
		}
		for sid, reason := range r.Skipped {
			skipped = append(skipped, object{"workspaceID": id, "sessionID": sid, "reason": reason})
		}
	}
	b.result = object{"deleted": len(removed), "skipped": len(skipped), "removed": removed, "skippedItems": skipped}
	return b.result, nil
}
