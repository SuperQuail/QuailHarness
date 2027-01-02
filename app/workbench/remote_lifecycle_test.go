package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

type lifecycleRunner struct {
	*watchedRemote
	lost, exit                   bool
	calls, stops, waits, queries int
	last                         core.ToolContext
}

func (r *lifecycleRunner) ValidateWorkspace(context.Context, core.WorkspaceRef) error { return nil }
func (r *lifecycleRunner) WorkspaceRoot(context.Context, core.WorkspaceRef) (string, error) {
	return r.root, nil
}
func (r *lifecycleRunner) CheckWorkspaceCommand(context.Context, core.ToolContext) (core.Decision, error) {
	return core.Decision{Verdict: "allow"}, nil
}
func (r *lifecycleRunner) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if tc.Call.Tool.Name == "job_stop" {
		r.stops++
		return json.RawMessage(`{"job_id":"job1","state":"StopRequested"}`), nil
	}
	r.calls++
	r.last = tc
	if r.lost {
		return nil, core.ErrOutcomeUnknown
	}
	return json.RawMessage(`{"job_id":"job1","process_ref":"opaque","state":"Running"}`), nil
}
func (r *lifecycleRunner) Reconcile(ctx context.Context, id string) (core.ToolResult, error) {
	r.queries++
	if id != r.last.ActionID || r.lost {
		return core.ToolResult{}, core.ErrOutcomeUnknown
	}
	return core.ToolResult{ActionID: id, CallID: r.last.CallID, State: "Failed"}, nil
}
func (r *lifecycleRunner) WaitJob(ctx context.Context, id, ref string) (json.RawMessage, error) {
	r.waits++
	if !r.exit || id != "job1" || ref != "opaque" {
		return nil, core.ErrOutcomeUnknown
	}
	return json.RawMessage(`{"job_id":"job1","process_ref":"opaque","state":"Exited","exit_code":0}`), nil
}
func lifecycleConfig(t *testing.T) (Config, *lifecycleRunner) {
	t.Helper()
	r := &lifecycleRunner{watchedRemote: &watchedRemote{fakeRemote: &fakeRemote{root: "/srv/work", id: "account+inode"}, node: "ssh:dev", gen: "gen1"}}
	cfg := Config{DataDir: t.TempDir(), RequireTransport: true, Remote: func(ctx context.Context, w Workspace) (Remote, error) {
		r.done = make(chan struct{})
		r.closed = false
		return r, nil
	}}
	return cfg, r
}
func TestSSHConnectReconcilesAndCloseStops(t *testing.T) {
	for _, ack := range []bool{false, true} {
		cfg, r := lifecycleConfig(t)
		r.exit = ack
		m, err := Open(t.Context(), cfg)
		check(t, err)
		defer m.Close()
		w := register(t, m, OpenInput{Host: "dev", Root: r.root, Access: core.WorkspaceWrite})
		if m.slots[w.ID].engine == nil {
			t.Fatal("explicit connection did not open engine")
		}
		e := engine(t, m, w)
		_, err = e.RemoteTerminal(t.Context(), app.RemoteTerminalRequest{WorkspaceID: w.ID, Action: "start", Key: "one", Text: "sample"})
		check(t, err)
		err = m.Close()
		c := m.Connection(w.ID)
		if !r.closed || r.calls != 1 || r.stops != 1 || r.waits == 0 {
			t.Fatal("missing shutdown barrier", r.calls, r.stops, r.waits, c)
		}
		if ack && (err != nil || c.Stop != "confirmed") || !ack && (!errors.Is(err, core.ErrOutcomeUnknown) || c.Stop != "unknown") {
			t.Fatal(ack, err, c)
		}
	}
}
func TestSSHUnknownAfterRestart(t *testing.T) {
	cfg, r := lifecycleConfig(t)
	ctx := t.Context()
	r.lost = true
	m, err := Open(ctx, cfg)
	check(t, err)
	defer m.Close()
	w := register(t, m, OpenInput{Host: "dev", Root: r.root, Access: core.WorkspaceWrite})
	e := engine(t, m, w)
	_, err = e.RemoteTerminal(ctx, app.RemoteTerminalRequest{WorkspaceID: w.ID, Action: "start", Key: "one", Text: "sample"})
	if err == nil {
		t.Fatal("missing failure")
	}
	if err = m.Close(); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("unconfirmed shutdown", err)
	}
	m, err = Open(ctx, cfg)
	check(t, err)
	defer m.Close()
	if c := m.Connection(w.ID); c.State != Unconnected || r.queries != 0 {
		t.Fatal("implicit recovery", c, r.queries)
	}
	check(t, m.Connect(ctx, w.ID, core.WorkspaceWrite))
	if c := m.Connection(w.ID); c.State != Pending || r.queries != 1 || r.calls != 1 {
		t.Fatal("missing reconciliation", c, r.queries, r.calls)
	}
	if _, err := r.guard(true); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("pending accepted write", err)
	}
	r.lost = false
	check(t, m.Connect(ctx, w.ID, core.ReadOnly))
	if c := m.Connection(w.ID); c.State != Ready || c.Access != core.ReadOnly || r.queries != 2 || r.calls != 1 {
		t.Fatal("unexpected replay", c, r.queries, r.calls)
	}
	if _, err := engine(t, m, w).RemoteTerminal(ctx, app.RemoteTerminalRequest{WorkspaceID: w.ID, Action: "start", Key: "two", Text: "sample"}); !errors.Is(err, core.ErrDenied) {
		t.Fatal("read-only engine", err)
	}
}
