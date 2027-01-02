package workbench

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestSSHExplicitOnly(t *testing.T) {
	ctx := t.Context()
	calls := 0
	cfg := Config{DataDir: t.TempDir(), Remote: func(_ context.Context, w Workspace) (Remote, error) {
		calls++
		return &fakeRemote{root: w.Root, id: "remote"}, nil
	}}
	m := manager(t, cfg)
	in := OpenInput{Host: "dev", Root: "/srv/work"}
	w := register(t, m, in)
	check(t, m.Close())
	m = manager(t, cfg)
	if _, err := m.Runner(ctx, w.ID); err == nil || calls != 1 {
		t.Fatalf("passive runner dialed %d times after restart, err=%v", calls-1, err)
	}
	if _, err := m.Engine(ctx, w.ID); err == nil || calls != 1 {
		t.Fatalf("passive engine dialed %d times after restart, err=%v", calls-1, err)
	}
	check(t, m.Reconnect(ctx, w.ID))
	if _, err := m.Runner(ctx, w.ID); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	if _, err := m.OpenWorkspace(ctx, OpenInput{Host: "alias", Root: w.Root}); !errors.Is(err, core.ErrConflict) {
		t.Fatal("duplicate writer", err)
	}
}
func TestSSHRejectBeforeDial(t *testing.T) {
	calls := 0
	m := manager(t, Config{DataDir: t.TempDir(), Remote: func(context.Context, Workspace) (Remote, error) { calls++; return nil, core.ErrDenied }})
	for _, in := range []OpenInput{{Host: "_dev", Root: "/srv"}, {Host: strings.Repeat("d", 253), Root: "/srv"}, {Host: "dev", Root: "/work\\repo"}, {Host: "dev", Root: "/work/\t"}, {Host: "dev", Root: "/" + strings.Repeat("x", 4096)}} {
		if _, err := m.OpenWorkspace(t.Context(), in); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("bad input reached dial: %v", err)
		}
	}
	if calls != 0 {
		t.Fatal("dials", calls)
	}
}

type watchedRemote struct {
	*fakeRemote
	node, gen string
	done      chan struct{}
	guard     func(bool) (func(error), error)
}

func (r *watchedRemote) Done() <-chan struct{}                            { return r.done }
func (r *watchedRemote) NodeID() string                                   { return r.node }
func (r *watchedRemote) Generation() string                               { return r.gen }
func (r *watchedRemote) Capabilities() []string                           { return []string{"files", "reconcile", "sandbox"} }
func (r *watchedRemote) BindOperations(f func(bool) (func(error), error)) { r.guard = f }
func (r *watchedRemote) Reconnect(context.Context) error                  { r.done = make(chan struct{}); return nil }

func TestSSHCancelAfterRegistration(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := &watchedRemote{fakeRemote: &fakeRemote{root: "/srv", id: "node-root"}, node: "ssh:dev", gen: "gen1", done: make(chan struct{})}
	var id string
	m := manager(t, Config{DataDir: t.TempDir(), RequireTransport: true,
		Remote:            func(context.Context, Workspace) (Remote, error) { return r, nil },
		ConnectionChanged: func(w Workspace) { id = w.ID; cancel() },
	})
	_, err := m.OpenWorkspace(ctx, OpenInput{Host: "dev", Root: r.root, Access: core.WorkspaceWrite})
	if !errors.Is(err, context.Canceled) || !r.closed || m.Connection(id).State != Disconnected {
		t.Fatal("canceled registration retained a transport", err, r.closed, m.Connection(id))
	}
}

func TestSSHConnectionFence(t *testing.T) {
	ctx := t.Context()
	r := &watchedRemote{fakeRemote: &fakeRemote{root: "/srv", id: "node-root"}, node: "ssh:dev", gen: "gen1", done: make(chan struct{})}
	changed := make(chan struct{}, 20)
	m := manager(t, Config{DataDir: t.TempDir(), Remote: func(context.Context, Workspace) (Remote, error) { return r, nil }, ConnectionChanged: func(Workspace) { changed <- struct{}{} }})
	w := register(t, m, OpenInput{Host: "Dev", Root: r.root, Access: core.ReadOnly})
	old := m.Connection(w.ID)
	closed, guard := r.done, r.guard
	if old.State != Ready || old.Access != core.ReadOnly || !old.Sandbox {
		t.Fatal(old)
	}
	if _, err := guard(true); !errors.Is(err, core.ErrDenied) {
		t.Fatal("read grant allowed mutation", err)
	}
	check(t, m.Connect(ctx, w.ID, core.WorkspaceWrite))
	now := m.Connection(w.ID)
	close(closed)
	if now.Epoch <= old.Epoch || m.SetPending(w.ID, old.Epoch, true) {
		t.Fatal("stale epoch")
	}
	if _, err := guard(true); !errors.Is(err, core.ErrConflict) {
		t.Fatal("stale guard", err)
	}
	finish, err := r.guard(true)
	check(t, err)
	if m.Connection(w.ID).InFlight != 1 {
		t.Fatal(m.Connection(w.ID))
	}
	finish(core.ErrOutcomeUnknown)
	if _, err := r.guard(true); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("pending writer", err)
	}
	if !m.SetPending(w.ID, now.Epoch, false) {
		t.Fatal("reconciled")
	}
	for _, p := range []*string{&r.gen, &r.id, &r.root, &r.repo, &r.node} {
		v := *p
		*p = "different"
		if _, err := r.guard(true); !errors.Is(err, core.ErrConflict) {
			t.Fatal("moved", err)
		}
		*p = v
	}
	m.mu.Lock()
	m.data.Workspaces[0].Version++
	m.mu.Unlock()
	if _, err := r.guard(true); !errors.Is(err, core.ErrConflict) {
		t.Fatal("stale workspace", err)
	}
	m.mu.Lock()
	m.data.Workspaces[0].Version--
	m.mu.Unlock()
	for len(changed) > 0 {
		<-changed
	}
	close(r.done)
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("no close notification")
	}
	if c := m.Connection(w.ID); c.State != Disconnected {
		t.Fatal(c)
	}
	if _, err := m.Runner(ctx, w.ID); err == nil {
		t.Fatal("reopened dead link")
	}
}
