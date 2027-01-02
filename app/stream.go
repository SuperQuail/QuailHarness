package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

// Engine.mu protects the active turns and subscriptions for one run. A reader
// can hold at most one immutable final snapshot per task, never a delta queue.
type turnPreview struct {
	active   map[string]*previewBuffer
	watchers map[*previewWatcher]struct{}
}

type previewWatcher struct {
	pending map[string]previewSnapshot
}

type previewBuffer struct {
	base          Event
	text          strings.Builder
	summary       strings.Builder
	reasoningKind string
	summaryFull   bool
	full          bool
	tool          bool
	flush         *time.Timer
}

func (e *Engine) previewRunLocked(id string) *turnPreview {
	if e.previews == nil {
		e.previews = make(map[string]*turnPreview)
	}
	if e.previews[id] == nil {
		e.previews[id] = &turnPreview{active: make(map[string]*previewBuffer), watchers: make(map[*previewWatcher]struct{})}
	}
	return e.previews[id]
}

func (e *Engine) releasePreviewLocked(id string) {
	r := e.previews[id]
	if len(r.active) == 0 && len(r.watchers) == 0 {
		delete(e.previews, id)
	}
}

func (e *Engine) beginPreview(t taskRow, turnID string) *previewBuffer {
	p := &previewBuffer{base: Event{RunID: t.RunID, TaskID: t.ID, InstanceID: t.InstanceID, TurnID: turnID}}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.previewRunLocked(t.RunID).active[turnID] = p
	return p
}

func (e *Engine) endPreview(p *previewBuffer, reply core.Reply, success bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.previews[p.base.RunID]
	if p.flush != nil {
		p.flush.Stop()
	}
	delete(r.active, p.base.TurnID)
	e.releasePreviewLocked(p.base.RunID)
	// A short turn can finish while WatchRun is still delivering model.started.
	// Only live watchers can take this frame, never a later history replay.
	if !success || len(r.watchers) == 0 || p.text.Len() == 0 && !p.tool || !strings.HasPrefix(reply.Text, p.text.String()) {
		return
	}
	// Final public summaries have their own durable event. Never let a
	// late transient preview overwrite it while draining fast turns.
	last := previewSnapshot{base: p.base, text: p.text.String(), tool: p.tool}
	for w := range r.watchers {
		w.pending[p.base.TaskID] = last
	}
	close(e.changed)
	e.changed = make(chan struct{})
}

func (e *Engine) previewDelta(p *previewBuffer, d core.Delta) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.previews[p.base.RunID]
	if r == nil || r.active[p.base.TurnID] != p {
		return
	}
	immediate := true
	switch d.Kind {
	case "reasoning_summary":
		if d.Text == "" || p.summaryFull {
			return
		}
		if len(d.Text) > (1<<20)-p.summary.Len() {
			p.summaryFull = true
			return
		}
		immediate = p.summary.Len() == 0
		p.reasoningKind = d.ReasoningKind
		p.summary.WriteString(d.Text)
	case "text":
		if p.full || d.Text == "" {
			return
		}
		// Freeze the prefix on overflow. Never silently switch to a suffix.
		if len(d.Text) > (1<<20)-p.text.Len() {
			p.full = true
			return
		}
		immediate = p.text.Len() == 0
		p.text.WriteString(d.Text)
	case "tool_args":
		if p.tool {
			return
		}
		p.tool = true
	default:
		return
	}
	if immediate {
		close(e.changed)
		e.changed = make(chan struct{})
	} else if p.flush == nil {
		p.flush = time.AfterFunc(40*time.Millisecond, func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			if r.active[p.base.TurnID] == p {
				p.flush = nil
				close(e.changed)
				e.changed = make(chan struct{})
			}
		})
	}
}

type previewSnapshot struct {
	base          Event
	text          string
	summary       string
	reasoningKind string
	tool          bool
}

func (e *Engine) snapshots(id string, w *previewWatcher) (<-chan struct{}, []previewSnapshot) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.previewRunLocked(id)
	r.watchers[w] = struct{}{}
	var out []previewSnapshot
	for _, p := range w.pending {
		out = append(out, p)
	}
	for _, p := range r.active {
		out = append(out, previewSnapshot{base: p.base, text: p.text.String(), summary: p.summary.String(), reasoningKind: p.reasoningKind, tool: p.tool})
	}
	return e.changed, out
}

func (e *Engine) unsubscribePreview(id string, w *previewWatcher) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r := e.previews[id]; r != nil {
		delete(r.watchers, w)
		e.releasePreviewLocked(id)
	}
}

func (e *Engine) takePreview(w *previewWatcher, ev Event) (previewSnapshot, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := w.pending[ev.TaskID]
	if ok && p.base.TurnID == ev.TurnID {
		delete(w.pending, ev.TaskID)
		return p, true
	}
	return previewSnapshot{}, false
}

// WatchRun replays durable events after the caller's cursor, then follows
// the run. Transient events reuse the consumed cursor. Replace preview text
// by TurnID. Disconnecting a watcher never controls the underlying run.
func (e *Engine) WatchRun(ctx context.Context, runID string, after int64, emit func(Event) error) error {
	if emit == nil || !validIndexID(runID) {
		return core.ErrInvalid
	}
	w := &previewWatcher{pending: make(map[string]previewSnapshot)}
	defer e.unsubscribePreview(runID, w)
	seen := make(map[string]previewSnapshot)
	preview := func(p previewSnapshot, version int64) error {
		ev := p.base
		ev.Seq, ev.Version = after, version
		prev := seen[ev.TurnID]
		if len(p.summary) > len(prev.summary) {
			ev.Kind, ev.Data = "model.reasoning.preview", raw(reasoningEvent{Text: p.summary, ReasoningKind: p.reasoningKind})
			if err := emit(ev); err != nil {
				return err
			}
		}
		if len(p.text) > len(prev.text) {
			ev.Kind, ev.Data = "model.preview", raw(map[string]string{"text": p.text})
			if err := emit(ev); err != nil {
				return err
			}
		}
		if p.tool && !prev.tool {
			ev.Kind, ev.Data = "model.tool", raw(map[string]string{"state": "preparing"})
			if err := emit(ev); err != nil {
				return err
			}
		}
		seen[ev.TurnID] = p
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Capture the wakeup and snapshots before reading the high water mark.
		// This also orders each preview after its committed model.started.
		ch, previews := e.snapshots(runID, w)
		r, err := e.Runs().Status(ctx, runID)
		if err != nil {
			return err
		}
		if after < 0 || after > r.Cursor {
			return core.ErrCursorExpired
		}
		if after < r.Cursor {
			for after < r.Cursor {
				if err := ctx.Err(); err != nil {
					return err
				}
				ev, err := read[Event](ctx, e, "events:"+runID, fmt.Sprintf("%020d", after+1))
				if errors.Is(err, core.ErrNotFound) {
					return core.ErrCursorExpired
				}
				if err != nil {
					return err
				}
				if !ev.Persistent || ev.RunID != runID || ev.Seq != after+1 {
					return core.ErrCursorExpired
				}
				if ev.Kind == "model.completed" {
					if p, ok := e.takePreview(w, ev); ok {
						if err := preview(p, r.Version); err != nil {
							return err
						}
					}
					delete(seen, ev.TurnID)
				}
				if err := emit(ev); err != nil {
					return err
				}
				after++
			}
			continue
		}
		if terminal(r.State) {
			return nil
		}
		for _, p := range previews {
			if err := preview(p, r.Version); err != nil {
				return err
			}
		}
		if err := e.wait(ctx, ch); err != nil {
			return err
		}
	}
}
