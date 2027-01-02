package workbench

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func TestDeleteReadOnlyWorkspaceTargets(t *testing.T) {
	h := &host{mode: core.ReadOnly}
	engines := map[string]*app.Engine{}
	ctx := context.WithValue(t.Context(), stateEngines{}, engines)
	var targets []target
	for _, workspace := range []string{"a", "b", "offline"} {
		e := titleEngine(t, app.Config{Mode: core.ReadOnly, ModelID: "mock/demo", DataDir: t.TempDir()})
		s, err := e.Sessions().Create(ctx, app.SessionConfig{ID: "same", Scope: workspace, Mode: core.ReadOnly})
		if err != nil || s.AccessMode != core.ReadOnly {
			t.Fatal(s, err)
		}
		engines[workspace] = e
		targets = append(targets, target{workspace, s.ID})
	}
	p, err := h.preview(ctx, targets)
	if err != nil {
		t.Fatal(err)
	}
	offline := engines["offline"]
	delete(engines, "offline")
	q := request{Token: p["token"].(string), Targets: targets}
	for range 2 {
		r, err := h.confirm(ctx, q)
		if err != nil || r["deleted"] != 2 || r["skipped"] != 1 || len(r["removed"].([]target)) != 2 {
			t.Fatal(r, err)
		}
		if skip := r["skippedItems"].([]object)[0]; skip["workspaceID"] != "offline" || skip["sessionID"] != "same" || skip["reason"] != "unavailable" {
			t.Fatal(skip)
		}
	}
	if _, err := offline.Sessions().Get(ctx, "same"); err != nil {
		t.Fatal(err)
	}
	for _, e := range engines {
		if _, err := e.Sessions().Get(ctx, "same"); !errors.Is(err, core.ErrNotFound) {
			t.Fatal(err)
		}
	}
}

// Drive both workspace engines through the host ticket. A valid confirmation
// for one workspace must never grant permission to stop work in another.
func TestDeleteTicketRequiresStopOnlyWhileRunning(t *testing.T) {
	for _, state := range []string{"running", "stopped"} {
		t.Run(state, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			started, stopped := make(chan struct{}), make(chan struct{})
			model := core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
				close(started)
				<-ctx.Done()
				close(stopped)
				return core.Reply{}, ctx.Err()
			})
			engines := map[string]*app.Engine{}
			for _, id := range []string{"a", "b"} {
				e, err := app.Open(ctx, app.Config{Model: model, DataDir: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				defer e.Close()
				engines[id] = e
			}
			ctx = context.WithValue(ctx, stateEngines{}, engines)
			create := func(workspace string) *app.Session {
				t.Helper()
				s, err := engines[workspace].Sessions().Create(ctx, app.SessionConfig{Scope: workspace})
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			active, idle, keep := create("a"), create("b"), create("a")
			run, err := active.Send(ctx, "wait")
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if state == "stopped" {
				if _, err := engines["a"].Runs().Cancel(ctx, run.ID, "", app.Expect(run.Version)); err != nil {
					t.Fatal(err)
				}
				if result, err := engines["a"].Runs().Wait(ctx, run.ID); err != nil || result.State != "Cancelled" {
					t.Fatal("stop not confirmed", result, err)
				}
			}
			h := &host{mode: core.FullAccess}
			targets := []target{{"a", active.ID}, {"b", idle.ID}, {"a", keep.ID}}
			p, err := h.preview(ctx, targets)
			if err != nil {
				t.Fatal(err)
			}
			var offered bool
			for _, item := range p["items"].([]object) {
				if item["sessionID"] == active.ID {
					if state == "running" {
						offered = item["canStop"] == true && item["reason"] == state && item["running"] == true
					} else {
						offered = item["eligible"] == true && item["canStop"] == false && item["running"] == false
					}
				}
			}
			if !offered {
				t.Fatal("wrong deletion eligibility for session")
			}
			q := request{Token: p["token"].(string), Targets: targets[:2]}
			want := "stop_and_delete"
			if state == "stopped" {
				want = ""
			}
			for _, decision := range []string{"", "delete_selected", "stop_and_delete", "discard_unconfirmed", "stop_and_discard_unconfirmed", "unexpected"} {
				if decision == want {
					continue
				}
				q.Decision = decision
				if _, err = h.confirm(ctx, q); !errors.Is(err, core.ErrDenied) {
					t.Fatalf("unexpected authorization for %q: %v", decision, err)
				}
			}
			q.Decision = want
			q.Targets = []target{targets[0], {"b", keep.ID}}
			if _, err = h.confirm(ctx, q); !errors.Is(err, core.ErrDenied) {
				t.Fatal("wrong workspace accepted", err)
			}
			select {
			case <-stopped:
				if state == "running" {
					t.Fatal("preview or invalid decision stopped the model")
				}
			default:
				if state == "stopped" {
					t.Fatal("stop receipt preceded model exit")
				}
			}
			if _, err = engines["b"].Sessions().Get(ctx, idle.ID); err != nil {
				t.Fatal("partial deletion before valid confirmation", err)
			}
			q.Targets = targets[:2]
			for range 2 {
				result, err := h.confirm(ctx, q)
				if err != nil || result["deleted"] != 2 || result["skipped"] != 0 {
					t.Fatal("confirmation or replay", result, err)
				}
			}
			select {
			case <-stopped:
			default:
				t.Fatal("deletion returned with model still running")
			}
			for _, target := range q.Targets {
				if _, err := engines[target.WorkspaceID].Sessions().Get(ctx, target.SessionID); !errors.Is(err, core.ErrNotFound) {
					t.Fatal("selected session still exists", err)
				}
			}
			q.Targets = targets
			if _, err = h.confirm(ctx, q); !errors.Is(err, core.ErrConflict) {
				t.Fatal("replay expanded the selection", err)
			}
			if _, err = engines["a"].Sessions().Get(ctx, keep.ID); err != nil {
				t.Fatal("unticked session removed", err)
			}
		})
	}
}
