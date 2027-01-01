package workbench

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

type sshProbe struct {
	*lostTerminal
	node, root string
	done       chan struct{}
}

func (r *sshProbe) Root() string { return r.root }
func (r *sshProbe) WorkspaceRoot(context.Context, core.WorkspaceRef) (string, error) {
	return r.root, nil
}
func (r *sshProbe) Identity() string { return "target-" + r.root }
func (r *sshProbe) NodeID() string   { return r.node }
func (r *sshProbe) Capabilities() []string {
	return []string{"files", "reconcile", "jobs", "sandbox", "exec", "tty"}
}
func (r *sshProbe) Done() <-chan struct{}                          { return r.done }
func (r *sshProbe) BindOperations(func(bool) (func(error), error)) {}
func sshTestHost(t *testing.T) (*host, *probe, **sshProbe) {
	t.Helper()
	h := policyHost(t)
	h.mode = core.FullAccess
	h.ssh = true
	h.window = func(string, string) error { return nil }
	h.life = t.Context()
	var last *sshProbe
	cfg := catalog.Config{DataDir: t.TempDir(), Engine: h.engineConfig(), RequireTransport: true, ConnectionChanged: h.sshChanged, RemotePolicy: h.sshPolicy,
		Remote: func(ctx context.Context, w catalog.Workspace) (catalog.Remote, error) {
			last = &sshProbe{lostTerminal: &lostTerminal{generation: "gen", exited: true}, node: w.NodeID, root: w.Root, done: make(chan struct{})}
			return last, nil
		}}
	m, err := catalog.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.manager = m
	t.Cleanup(func() { _ = m.Close() })
	return h, &probe{t: t, p: &endpoint{host: "127.0.0.1:4199", token: "offline-probe", call: h.call}}, &last
}
func TestSSHOutboundBoundToWorkspaceEpochAndRoute(t *testing.T) {
	h, p, _ := sshTestHost(t)
	ctx := t.Context()
	srv, seen := fakeProvider(t, "ok")
	other, diverted := fakeProvider(t, "unexpected")
	savePolicy(t, h, func(d *settings.Document) {
		d.Catalog.Providers[0].URL = srv.URL + "/v1"
		d.Catalog.ToolModel = "audit"
		d.Catalog.ApprovalModel = "audit"
	})
	open := func(root string) string {
		return p.ok(object{"op": "open", "host": "dev", "root": root, "decision": "confirm", "permission": "read"})["id"].(string)
	}
	id := open("/srv/work")
	otherID := open("/srv/other")
	w, err := h.manager.Workspace(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	epoch := h.manager.Connection(id).Epoch
	primary, audit := h.models().pins["primary"], h.models().pins["audit"]
	access := p.ok(object{"op": "sshAccess", "workspaceID": id})
	if len(access["routes"].([]any)) != 2 {
		t.Fatal(access)
	}
	policy := h.sshPolicy(w, epoch)
	if _, err := policy.ResolveModel(ctx, primary); !errors.Is(err, errSSHOutbound) {
		t.Fatal("unexpected unapproved model", err)
	}
	grant := func(ids ...string) {
		p.ok(reviewGrant(id, reviewAccess(p, id), ids...))
	}
	grant(primary)
	if _, err := policy.ResolveModel(ctx, audit); !errors.Is(err, errSSHOutbound) {
		t.Fatal("private route inherited", err)
	}
	another, err := h.manager.Workspace(ctx, otherID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.sshPolicy(another, h.manager.Connection(otherID).Epoch).ResolveModel(ctx, primary); !errors.Is(err, errSSHOutbound) {
		t.Fatal("cross-workspace grant", err)
	}
	e, err := h.manager.Engine(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	session, err := e.Sessions().Create(ctx, app.SessionConfig{ID: "manual", Scope: id})
	if err != nil {
		t.Fatal(err)
	}
	if session.AccessMode != core.ReadOnly {
		t.Fatal("local privileges leaked", session.AccessMode)
	}
	model, err := policy.ResolveModel(ctx, primary)
	if err != nil {
		t.Fatal(err)
	}
	req := core.Request{Messages: []core.Message{{Role: "user", Text: "sample"}}}
	if _, err = model.Generate(ctx, req); err != nil || len(seen) != 1 {
		t.Fatal("permitted model", err, len(seen))
	}
	grant()
	if _, err = model.Generate(ctx, req); err == nil || len(seen) != 1 {
		t.Fatal("cached client sent after revocation", err, len(seen))
	}
	grant(primary)
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[0].URL = other.URL + "/v1" })
	if _, err = model.Generate(ctx, req); err == nil || len(seen) != 1 {
		t.Fatal("old client sent after rebind", err)
	}
	if _, err = policy.ResolveModel(ctx, h.models().pins["primary"]); err == nil || len(diverted) != 0 {
		t.Fatal("same-id change inherited grant", err)
	}
	previous := reviewAccess(p, id)
	p.ok(object{"op": "reconnect", "workspaceID": id, "decision": "confirm", "permission": "read"})
	if status, _ := p.post(reviewGrant(id, previous, h.models().selected)); status != 409 {
		t.Fatal("stale authorization")
	}
	if _, err = policy.ResolveModel(ctx, primary); err == nil {
		t.Fatal("stale policy")
	}
}
func TestSSHHostTerminalAndDisable(t *testing.T) {
	h, p, last := sshTestHost(t)
	id := p.ok(object{"op": "open", "host": "dev", "root": "/srv/probe", "permission": "read", "decision": "confirm"})["id"].(string)
	terminal := object{"op": "terminal", "action": "start", "text": "sample", "key": "run", "workspaceID": id}
	if status, _ := p.post(terminal); status == 200 || (*last).starts != 0 {
		t.Fatal("read grant started terminal")
	}
	p.ok(object{"op": "reconnect", "workspaceID": id, "permission": "write", "decision": "confirm"})
	p.ok(terminal)
	if (*last).starts != 1 {
		t.Fatal("terminal start missing")
	}
	ops := p.ok(object{"op": "sshOperations", "workspaceID": id})["operations"].([]any)
	if len(ops) == 0 || ops[0].(object)["kind"] != "start" || ops[0].(object)["process_ref"] != nil {
		t.Fatal("operation projection")
	}
	out := p.ok(object{"op": "sshEnable", "decision": "disable"})
	if out["sshStop"] != "confirmed" || (*last).stops != 1 || (*last).waits == 0 || h.sshWritable(id) {
		t.Fatal(out, (*last).stops, (*last).waits)
	}
	if status, _ := p.post(terminal); status == 200 || (*last).starts != 1 {
		t.Fatal("disabled terminal")
	}
}
func TestSSHStartupAndDiagnostics(t *testing.T) {
	s, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetDesktopSSH(true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ desktop, blocked, flag, want bool }{{true, false, false, true}, {true, true, true, false}, {false, false, false, false}, {false, false, true, true}} {
		h := &host{settings: s, sshDisabled: tc.blocked}
		if tc.desktop {
			h.window = func(string, string) error { return nil }
		}
		h.restoreSSH(s, Options{SSH: tc.flag, DisableSSH: tc.blocked})
		if h.sshEnabled() != tc.want {
			t.Fatal(tc)
		}
		if !h.sshConfigurable() {
			if _, err := h.call(t.Context(), request{Op: "sshEnable", Decision: "confirm"}, nil); !errors.Is(err, core.ErrDenied) {
				t.Fatal("host ceiling", err)
			}
		}
	}
	for cause, part := range map[error]string{core.ErrSandboxUnavailable: "bwrap", errors.New("SSH host key verification failed"): "指纹", errors.New("SSH authentication failed"): "认证", errors.New("private detail"): "qh-runner"} {
		_, message := reason(sshFailure(cause))
		if !strings.Contains(message, part) || strings.Contains(message, "private") {
			t.Fatal(message)
		}
	}
}
