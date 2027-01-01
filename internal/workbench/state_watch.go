package workbench

import (
	"context"
	"sync"

	"github.com/superquail/quailharness/core"
)

// A subscription carries invalidations only. All data reads and mutations
// still check the current scope, permissions, session and run independently.
type stateChange struct {
	kind, workspaceID, sessionID, projectID string
}

func (c stateChange) event(revision int64) object {
	v := object{"kind": c.kind, "revision": revision}
	if c.workspaceID != "" {
		v["workspaceID"] = c.workspaceID
	}
	if c.sessionID != "" {
		v["sessionID"] = c.sessionID
	}
	if c.projectID != "" {
		v["projectID"] = c.projectID
	}
	return v
}

const replayLimit = 256

// All readers share one wakeup. A slow connection cannot hold the lock while
// flushing, pin the journal or keep an abandoned subscriber in a registry.
type stateJournal struct {
	mu      sync.Mutex
	entries [replayLimit]stateChange
	count   int64
	wake    chan struct{}
}

func (h *host) publish(c stateChange) {
	j := &h.changes
	j.mu.Lock()
	defer j.mu.Unlock()
	next := h.revision.Load() + 1
	j.entries[next%replayLimit] = c
	j.count = min(j.count+1, replayLimit)
	h.revision.Store(next)
	if j.wake != nil {
		close(j.wake)
		j.wake = nil
	}
}

// after counts *applied* events. First replay through the connection's high
// water mark, then signal ready at that same revision. An invalid or evicted
// cursor instead gets reset at the current revision and follows live events.
func (h *host) watchState(ctx context.Context, after int64, emit func(object) error) error {
	if after < 0 || emit == nil {
		return core.ErrInvalid
	}
	var shutdown <-chan struct{}
	if h.life != nil {
		shutdown = h.life.Done()
	}
	j := &h.changes
	var high int64 = -1
	opening := true
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if h.life != nil && h.life.Err() != nil {
			return h.life.Err()
		}
		j.mu.Lock()
		now := h.revision.Load()
		if high < 0 {
			high = now
		}
		var change stateChange
		switch {
		case after < now-j.count || after > now:
			after, opening = now, false
			change.kind = "reset"
		case opening && after == high:
			opening = false
			change.kind = "ready"
		case after < now:
			after++
			change = j.entries[after%replayLimit]
		default:
			if j.wake == nil {
				j.wake = make(chan struct{})
			}
			wake := j.wake
			j.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-shutdown:
				return h.life.Err()
			case <-wake:
				continue
			}
		}
		j.mu.Unlock()
		if err := emit(change.event(after)); err != nil {
			return err
		}
	}
}
