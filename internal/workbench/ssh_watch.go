package workbench

import (
	"context"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

type sshWatch struct {
	id     string
	epoch  int64
	cancel context.CancelFunc
}

// Called under sshMu. A late invalidation from an old transport must not
// cancel a newer subscription. Idle streams cannot rely on a future event.
func (h *host) expireSSHWatchesLocked(id string, c catalog.Connection) {
	for watch := range h.sshWatches {
		if id == "" || watch.id == id && (c.Epoch != watch.epoch || !h.sshAvailableLocked(c)) {
			delete(h.sshWatches, watch)
			watch.cancel()
		}
	}
}

// Bind before run lookup and wrap the final emitter. The run subscription
// still owns session, task, Bot visibility, cursor and payload validation.
func (h *host) bindSSHWatch(ctx context.Context, id string, epoch int64, e *app.Engine, emit func(object) error) (context.Context, func(object) error, func(), error) {
	valid := func() bool {
		c := h.manager.Connection(id)
		current, ok := h.online.Load(id)
		return c.Epoch == epoch && h.sshAvailableLocked(c) && ok && current == e
	}
	h.sshMu.Lock()
	defer h.sshMu.Unlock()
	if !valid() || emit == nil {
		return nil, nil, nil, core.ErrDenied
	}
	ctx, cancel := context.WithCancel(ctx)
	watch := &sshWatch{id: id, epoch: epoch, cancel: cancel}
	if h.sshWatches == nil {
		h.sshWatches = make(map[*sshWatch]struct{})
	}
	h.sshWatches[watch] = struct{}{}
	release := func() {
		h.sshMu.Lock()
		delete(h.sshWatches, watch)
		h.sshMu.Unlock()
		cancel()
	}
	checked := func(event object) error {
		h.sshMu.RLock()
		allowed := ctx.Err() == nil && valid()
		h.sshMu.RUnlock()
		if !allowed {
			return core.ErrDenied
		}
		return emit(event)
	}
	return ctx, checked, release, nil
}
