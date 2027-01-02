package workbench

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestSSHWatchRejectsLateEventsAcrossEpoch(t *testing.T) {
	h, p, _ := reviewSSHHost(t)
	id := reviewOpen(p, "/srv/events")
	other := reviewOpen(p, "/srv/unrelated")
	var delivered []string
	bind := func(id string) (context.Context, func(object) error) {
		t.Helper()
		e, err := h.manager.Engine(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		ctx, emit, release, err := h.bindSSHWatch(t.Context(), id, h.manager.Connection(id).Epoch, e, func(event object) error {
			delivered = append(delivered, event["kind"].(string))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		return ctx, emit
	}
	old, late := bind(id)
	peer, sendPeer := bind(other)
	w, err := h.manager.Workspace(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	epoch := h.manager.Connection(id).Epoch
	p.ok(object{"op": "reconnect", "workspaceID": id, "permission": "read", "decision": "confirm"})
	if h.manager.Connection(id).Epoch <= epoch || old.Err() == nil || !errors.Is(late(object{"kind": "old"}), core.ErrDenied) {
		t.Fatal("old subscription survived replacement")
	}
	fresh, send := bind(id)
	h.sshChanged(w)
	if fresh.Err() != nil || peer.Err() != nil || send(object{"kind": "new"}) != nil || sendPeer(object{"kind": "other"}) != nil {
		t.Fatal("unrelated watch canceled")
	}
	p.ok(object{"op": "sshEnable", "decision": "disable"})
	if fresh.Err() == nil || peer.Err() == nil || !errors.Is(send(object{"kind": "disabled"}), core.ErrDenied) || !errors.Is(sendPeer(object{"kind": "disabled"}), core.ErrDenied) {
		t.Fatal("disabled subscription survived")
	}
	if len(delivered) != 2 || delivered[0] != "new" || delivered[1] != "other" {
		t.Fatal("late delivery", delivered)
	}
}

// The model produces no more events. A watch must be actively canceled
// before any slow exit verification, not on the next event or Engine.Close.
func TestSSHWatchStopsBeforeExitReceipt(t *testing.T) {
	for _, action := range []string{"disable", "reconnect", "transport_closed"} {
		t.Run(action, func(t *testing.T) {
			h, p, peers := reviewSSHHost(t)
			model := newSSHBarrier(t)
			h.demo, h.fallbackID = true, "demo"
			h.fallback = core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
				return core.Reply{Text: "later"}, model.pause(ctx)
			})
			id := reviewOpen(p, "/srv/work")
			old := peers[id]
			if _, err := h.call(t.Context(), reviewStart(id), nil); err != nil {
				t.Fatal(err)
			}
			sid := p.ok(object{"op": "create", "workspaceID": id})["id"].(string)
			run := p.ok(object{"op": "send", "workspaceID": id, "sessionID": sid, "text": "wait", "key": "watch"})["runID"].(string)
			model.wait(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			q := request{Op: "watch", WorkspaceID: id, SessionID: sid, RunID: run}
			subscribed := make(chan struct{})
			var once sync.Once
			ended := make(chan error, 1)
			go func() {
				_, err := h.call(ctx, q, func(object) error { once.Do(func() { close(subscribed) }); return nil })
				ended <- err
			}()
			select {
			case <-subscribed:
			case err := <-ended:
				t.Fatal("subscription failed", err)
			case <-time.After(5 * time.Second):
				t.Fatal("watch not subscribed")
			}
			done := make(chan error, 1)
			if action == "transport_closed" {
				close(old.done)
				done <- nil
			} else {
				old.stopping = newSSHBarrier(t)
				change := request{Op: "sshEnable", Decision: "disable"}
				if action == "reconnect" {
					change = request{Op: "reconnect", WorkspaceID: id, Decision: "confirm", Permission: "read"}
				}
				go func() { _, err := h.call(ctx, change, nil); done <- err }()
				old.stopping.wait(t)
			}
			select {
			case err := <-ended:
				if !errors.Is(err, context.Canceled) && !errors.Is(err, core.ErrDenied) {
					t.Error("unexpected watch result", err)
				}
			case <-time.After(500 * time.Millisecond):
				t.Error("idle SSH watch survived revocation")
				cancel()
			}
			if old.stopping != nil {
				old.stopping.resume()
			}
			model.resume()
			if err := <-done; err != nil && ctx.Err() == nil {
				t.Fatal(err)
			}
		})
	}
}
