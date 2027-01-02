package workbench

import (
	"context"
	"errors"
	"sync"

	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
	"github.com/superquail/quailharness/internal/startuptrace"
)

var errBotStartup = errors.New("Bot 当前不可用，请检查本地数据目录后重试")

// One writer publishes each service once. Closing ready also publishes its
// failure to all waiters, including requests made during native launch.
type startupGate struct {
	ready chan struct{}
	err   error
}

func (g *startupGate) finish(err error) {
	g.err = err
	close(g.ready)
}

func (g *startupGate) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-g.ready:
		if err := ctx.Err(); err != nil {
			return err
		}
		return g.err
	}
}

type hostStartup struct {
	settings, bot startupGate
	workers       sync.WaitGroup
	runs          runMonitor
	recovered     sync.Map
	stopModelsDev func()
}

func newHostStartup() *hostStartup {
	return &hostStartup{settings: startupGate{ready: make(chan struct{})}, bot: startupGate{ready: make(chan struct{})}, runs: runMonitor{wake: make(chan struct{}, 1)}}
}

func (h *host) prepareServices(o Options) {
	b := h.boot
	store, err := settings.Open(h.dataDir)
	if err != nil {
		b.settings.finish(errSettings)
		b.bot.finish(errSettings)
		return
	}
	if !o.Demo && !o.DisableModelsDev {
		b.stopModelsDev = store.EnableModelsDev(h.life)
	}
	h.setSettings(store)
	h.restoreSSH(store, o)
	b.settings.finish(nil)
	h.publish(stateChange{kind: "settings.changed"})

	// Both recovery paths can access model policy and runner preferences.
	// Neither path needs the other to succeed or to finish first.
	b.workers.Go(h.recoverLocal)
	b.workers.Go(h.monitorRuns)
	svc, err := bot.Open(h.life, bot.Config{DataDir: h.dataDir, Model: h.botModel(), Targets: h.targets, Engine: h.engine, ReadRun: h.readBotRun, OnChange: h.botChanged})
	if err != nil {
		b.bot.finish(errBotStartup)
		return
	}
	h.bot = svc
	b.bot.finish(nil)
}

func (h *host) recoverLocal() {
	err := h.manager.RecoverLocal(h.life, func(id string, err error) {
		if err != nil {
			// An isolated failure cannot count as a restored workspace. Do not
			// record identifiers, paths, database errors or a permanent verdict.
			startuptrace.Add("recovery_errors", 1)
			return
		}
		h.boot.recovered.Store(id, struct{}{})
		h.publish(stateChange{kind: "workspace.updated", workspaceID: id})
	})
	if err == nil {
		// The scan finished. Individual failures are visible in the counters.
		startuptrace.Mark("recovery_done")
	} else if h.life.Err() == nil {
		startuptrace.Add("recovery_errors", 1)
	}
}

// HTTP has stopped accepting requests and the host lifetime is cancelled.
// Join both initializers before closing services and finally the manager.
func (h *host) shutdownServices() {
	h.boot.workers.Wait()
	h.sshActions.Lock()
	h.cancelSSHAttempts()
	h.clearSSHLogins()
	h.sshActions.Unlock()
	if h.bot != nil {
		_ = h.bot.Close()
	}
	if stop := h.boot.stopModelsDev; stop != nil {
		stop()
	}
}

func (h *host) waitBot(ctx context.Context) error {
	if h.boot != nil {
		if err := h.boot.bot.wait(ctx); err != nil {
			return err
		}
	}
	if h.bot == nil {
		return core.ErrDenied
	}
	return ctx.Err()
}

func (h *host) waitServices(ctx context.Context, op string) error {
	switch op {
	case "bootstrap", "watchState", "startupMark", "window", "windowDecision", "pickDirectory":
		return ctx.Err()
	case "bot", "botSnapshot", "botControl", "botStream", "control":
		return h.waitBot(ctx)
	}
	if h.boot != nil {
		return h.boot.settings.wait(ctx)
	}
	return ctx.Err()
}
