package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

// Pause outside the transport's in-flight window, on either side of the
// actual RPC. The Engine's real durable active index is open throughout.
type sshBarrier struct {
	entered, release chan struct{}
	once             sync.Once
}

func newSSHBarrier(t *testing.T) *sshBarrier {
	b := &sshBarrier{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(b.resume)
	return b
}
func (b *sshBarrier) pause(ctx context.Context) error {
	if b == nil {
		return nil
	}
	close(b.entered)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return nil
	}
}
func (b *sshBarrier) resume() { b.once.Do(func() { close(b.release) }) }
func (b *sshBarrier) wait(t *testing.T) {
	t.Helper()
	select {
	case <-b.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("barrier not reached")
	}
}

type reviewTransport struct {
	*sshProbe
	admit                        func(bool) (func(error), error)
	before, after, stopping      *sshBarrier
	starts, inputs, stops, waits atomic.Int32
	loseInput                    bool
}

func (r *reviewTransport) BindOperations(f func(bool) (func(error), error)) { r.admit = f }
func (r *reviewTransport) CheckWorkspaceCommand(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
	if tc.Root != r.Root() || tc.Mode != core.WorkspaceWrite || tc.WorkspaceEscalated {
		return core.Decision{}, core.ErrDenied
	}
	finish, err := r.admit(true)
	if err != nil {
		return core.Decision{}, err
	}
	finish(nil)
	return core.Decision{Verdict: "allow"}, nil
}
func (r *reviewTransport) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	name := tc.Call.Tool.Name
	if tc.Root != r.Root() || tc.Mode != core.WorkspaceWrite || tc.WorkspaceEscalated || tc.ActionID == "" {
		return nil, core.ErrDenied
	}
	if name == "exec_command" {
		if err := r.before.pause(ctx); err != nil {
			return nil, err
		}
	}
	finish, err := r.admit(core.WriteTool(name) && name != "job_stop")
	if err != nil {
		return nil, err
	}
	out := json.RawMessage(`{"job_id":"j1","process_ref":"ref","state":"Running"}`)
	switch name {
	case "exec_command":
		r.starts.Add(1)
	case "job_input":
		r.inputs.Add(1)
		if r.loseInput {
			err = core.ErrOutcomeUnknown
		}
	case "job_stop":
		r.stops.Add(1)
		out = json.RawMessage(`{"job_id":"j1","process_ref":"ref","state":"StopRequested"}`)
	default:
		err = core.ErrUnsupported
	}
	finish(err)
	if name == "exec_command" && err == nil {
		err = r.after.pause(ctx)
	}
	return out, err
}
func (r *reviewTransport) WaitJob(ctx context.Context, id, ref string) (json.RawMessage, error) {
	if id != "j1" || ref != "ref" {
		return nil, core.ErrConflict
	}
	finish, err := r.admit(false)
	if err != nil {
		return nil, err
	}
	r.waits.Add(1)
	err = r.stopping.pause(ctx)
	finish(err)
	return json.RawMessage(`{"job_id":"j1","process_ref":"ref","state":"Exited","exit_code":0}`), err
}
func reviewSSHHost(t *testing.T) (*host, *probe, map[string]*reviewTransport) {
	t.Helper()
	h := policyHost(t)
	h.ssh = true
	h.life = t.Context()
	h.window = func(string, string) error { return nil }
	peers := map[string]*reviewTransport{}
	cfg := catalog.Config{DataDir: t.TempDir(), Engine: h.engineConfig(), RequireTransport: true, RemotePolicy: h.sshPolicy, ConnectionChanged: h.sshChanged,
		Remote: func(ctx context.Context, w catalog.Workspace) (catalog.Remote, error) {
			r := &reviewTransport{sshProbe: &sshProbe{lostTerminal: &lostTerminal{generation: "service"}, root: w.Root, node: w.NodeID, done: make(chan struct{})}}
			peers[w.ID] = r
			return r, nil
		}}
	m, err := catalog.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.manager = m
	t.Cleanup(func() { _ = m.Close() })
	return h, &probe{t: t, p: &endpoint{host: "127.0.0.1:4199", token: "offline-probe", call: h.call}}, peers
}
func reviewStart(id string) request {
	return request{Op: "terminal", WorkspaceID: id, Action: "start", Key: "launch", Text: "sample"}
}
func TestSSHDisableFencesAllBeforeWaiting(t *testing.T) {
	h, _, peers := reviewSSHHost(t)
	ctx := t.Context()
	for _, root := range []string{"/srv/one", "/srv/two"} {
		v, err := h.call(ctx, request{Op: "open", Host: "dev", Root: root, Decision: "confirm", Permission: "write"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.call(ctx, reviewStart(v["id"].(string)), nil); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := h.manager.ListWorkspaces(ctx)
	if err != nil || len(ws) != 2 {
		t.Fatal(err, len(ws))
	}
	first, second := peers[ws[0].ID], peers[ws[1].ID]
	old, err := h.manager.Engine(ctx, ws[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	first.stopping, second.stopping = newSSHBarrier(t), newSSHBarrier(t)
	result := make(chan error, 1)
	go func() {
		v, err := h.call(ctx, request{Op: "sshEnable", Decision: "disable"}, nil)
		if err == nil && (v["sshStop"] != "confirmed" || v["sshEnabled"] != false) {
			err = errors.New("missing verified exits")
		}
		result <- err
	}()
	first.stopping.wait(t)
	if h.sshEnabled() {
		t.Error("SSH still enabled during shutdown")
	}
	_, err = old.RemoteTerminal(ctx, app.RemoteTerminalRequest{WorkspaceID: ws[1].ID, Action: "input", JobID: "j1", Text: "must not arrive", Key: "late"})
	if !errors.Is(err, core.ErrDenied) || second.inputs.Load() != 0 {
		t.Errorf("old Engine input after disable: err=%v writes=%d", err, second.inputs.Load())
	}
	if release, err := second.admit(true); err == nil {
		release(nil)
		t.Error("cached Runner admitted a new write while first exit blocked")
	}
	select {
	case <-second.stopping.entered:
	case <-time.After(500 * time.Millisecond):
		t.Error("second stop queued behind first exit")
	}
	second.stopping.resume()
	first.stopping.resume()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	for _, r := range peers {
		if r.starts.Load() != 1 || r.stops.Load() != 1 || r.waits.Load() != 1 {
			t.Fatalf("start/stop/wait = %d/%d/%d", r.starts.Load(), r.stops.Load(), r.waits.Load())
		}
	}
}
func TestSSHBotEnumerationWhileDispatching(t *testing.T) {
	for _, phase := range []string{"before_rpc", "after_rpc"} {
		t.Run(phase, func(t *testing.T) {
			h, p, peers := reviewSSHHost(t)
			ctx := t.Context()
			id := reviewOpen(p, "/srv/work")
			r := peers[id]
			p.ok(reviewGrant(id, reviewAccess(p, id), h.models().selected))
			barrier := newSSHBarrier(t)
			if phase == "before_rpc" {
				r.before = barrier
			} else {
				r.after = barrier
			}
			result := make(chan error, 1)
			go func() { _, err := h.call(ctx, reviewStart(id), nil); result <- err }()
			barrier.wait(t)
			e, err := h.manager.Engine(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			ops, err := e.RemoteOperations(ctx)
			if err != nil || len(ops) != 1 || ops[0].State != "Dispatched" {
				t.Fatal("intent is not durable", ops, err)
			}
			before := h.manager.Connection(id)
			if before.State != catalog.Ready || before.InFlight != 0 || r.starts.Load() != map[string]int32{"before_rpc": 0, "after_rpc": 1}[phase] {
				t.Fatal("wrong interleaving", before, r.starts.Load())
			}
			rev := h.revision.Load()
			targets, err := h.targets(ctx)
			if err != nil || len(targets) != 1 {
				t.Fatal(targets, err)
			}
			if now := h.manager.Connection(id); now != before || h.revision.Load() != rev {
				t.Errorf("Bot enumeration mutated connection %s -> %s (inFlight=%d)", before.State, now.State, now.InFlight)
			}
			if !slices.Equal(targets[0].Actions, []string{"view", "cancel"}) || len(r.queries) != 0 || r.stops.Load() != 0 || r.waits.Load() != 0 {
				t.Fatalf("enumeration granted dispatch or probed the peer %v", targets[0].Actions)
			}
			barrier.resume()
			if err := <-result; err != nil {
				t.Fatal("normal start failed", err)
			}
			if now := h.manager.Connection(id); now.State != catalog.Ready || r.starts.Load() != 1 {
				t.Errorf("completed start left state=%s starts=%d", now.State, r.starts.Load())
			}
			targets, err = h.targets(ctx)
			if err != nil || len(targets) != 1 || !slices.Contains(targets[0].Actions, "dispatch") {
				t.Error("healthy target lost dispatch", err)
			}
		})
	}
}
func TestSSHBotUnknownStillBlocksWrites(t *testing.T) {
	h, p, peers := reviewSSHHost(t)
	ctx := t.Context()
	id := reviewOpen(p, "/srv/work")
	r := peers[id]
	p.ok(reviewGrant(id, reviewAccess(p, id), h.models().selected))
	if _, err := h.call(ctx, reviewStart(id), nil); err != nil {
		t.Fatal(err)
	}
	r.loseInput = true
	q := request{Op: "terminal", WorkspaceID: id, Action: "input", Key: "lost", JobID: "j1", Text: "once"}
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	targets, err := h.targets(ctx)
	if err != nil || len(targets) != 1 || slices.Contains(targets[0].Actions, "dispatch") {
		t.Fatal("unknown dispatched", targets, err)
	}
	q.Key = "second"
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrOutcomeUnknown) || r.inputs.Load() != 1 || h.manager.Connection(id).State != catalog.Pending {
		t.Fatal(err, r.inputs.Load(), h.manager.Connection(id))
	}
	if release, err := r.admit(true); !errors.Is(err, core.ErrOutcomeUnknown) {
		if err == nil {
			release(nil)
		}
		t.Fatal("Runner permitted unknown", err)
	}
}
