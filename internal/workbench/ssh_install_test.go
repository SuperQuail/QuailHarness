package workbench

import (
	"context"
	"errors"
	"testing"
	"time"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

func TestSSHReconnectDoesNotBlockOtherWorkspaces(t *testing.T) {
	for _, action := range []string{"disconnect", "cancel"} {
		t.Run(action, func(t *testing.T) {
			h := policyHost(t)
			h.ssh, h.mode, h.life = true, core.FullAccess, t.Context()
			wait := newSSHBarrier(t)
			cfg := catalog.Config{DataDir: t.TempDir(), Engine: h.engineConfig(), RequireTransport: true,
				RemotePolicy: h.sshPolicy, ConnectionChanged: h.sshChanged,
				Remote: func(ctx context.Context, w catalog.Workspace) (catalog.Remote, error) {
					if w.Host == "slow" && w.Identity != "" {
						// Even a late successful dial must not revive a canceled grant.
						_ = wait.pause(ctx)
					}
					return &sshProbe{lostTerminal: &lostTerminal{generation: "gen", exited: true},
						node: w.NodeID, root: w.Root, done: make(chan struct{})}, nil
				},
			}
			var err error
			h.manager, err = catalog.Open(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer h.manager.Close()
			p := &probe{t: t, p: &endpoint{host: "127.0.0.1:4199", token: "offline", call: h.call}}
			id := p.ok(object{"op": "open", "host": "slow", "root": "/srv/slow", "permission": "write", "decision": "confirm"})["id"].(string)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := h.sshAction(ctx, request{Op: "reconnect", WorkspaceID: id, Permission: "write", Decision: "confirm"})
				done <- err
			}()
			wait.wait(t)
			p.fail(object{"op": "open", "host": "SLOW", "root": "/srv/slow", "permission": "read", "decision": "confirm"}, 409, "正在处理")
			other := reviewOpen(p, "/srv/other")
			p.ok(reviewGrant(other, reviewAccess(p, other), h.models().selected))
			p.ok(reviewGrant(other, reviewAccess(p, other)))
			if action == "disconnect" {
				p.ok(object{"op": "disconnect", "workspaceID": id})
			} else {
				cancel()
			}
			if err := <-done; !errors.Is(err, context.Canceled) || h.manager.Connection(id).State != catalog.Disconnected {
				t.Fatal("late dial survived cancellation", err, h.manager.Connection(id))
			}
			if !h.sshAvailable(h.manager.Connection(other)) {
				t.Fatal("unrelated workspace was disconnected")
			}
		})
	}
}
