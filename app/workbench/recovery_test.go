package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestRecoverLocalIsolatesWorkspaces(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var calls, connections atomic.Int32
	cfg := Config{DataDir: t.TempDir(), Engine: app.Config{
		Toolset: toolset.Editor(),
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			calls.Add(1)
			return core.Reply{Calls: []core.ProposedCall{{CallID: "w", Tool: core.ToolRef{Name: "write_file"}, Args: json.RawMessage(`{"path":"note.txt","content":"never"}`)}}}, nil
		}),
		Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
			return core.Decision{Verdict: "ask", Reason: "test approval"}, nil
		}),
	}, Remote: func(_ context.Context, w Workspace) (Remote, error) {
		connections.Add(1)
		return &fakeRemote{root: w.Root, id: "remote"}, nil
	}}
	m := manager(t, cfg)
	empty := register(t, m, OpenInput{Root: t.TempDir()})
	idle := register(t, m, OpenInput{Root: t.TempDir()})
	bad := register(t, m, OpenInput{Root: t.TempDir()})
	pending := register(t, m, OpenInput{Root: t.TempDir()})
	remote := register(t, m, OpenInput{Root: "/srv/project", Host: "offline"})
	_, err := engine(t, m, idle).Sessions().Create(ctx, app.SessionConfig{ID: "quiet"})
	check(t, err)
	session, err := engine(t, m, pending).Sessions().Create(ctx, app.SessionConfig{ID: "ask", Scope: "bot:alt"})
	check(t, err)
	result, err := session.Chat(ctx, "write")
	check(t, err)
	if result.ApprovalID == "" || calls.Load() != 1 {
		t.Fatalf("missing approval: %+v", result)
	}
	badDir, err := m.indexDir(bad.ID)
	check(t, err)
	check(t, os.MkdirAll(badDir, 0700))
	badFile := filepath.Join(badDir, "quail.db")
	garbage := bytes.Repeat([]byte("damaged"), 256)
	check(t, os.WriteFile(badFile, garbage, 0600))
	check(t, m.Close())
	m = manager(t, cfg)
	// Give the offline remote the same candidate signal as a local workspace.
	seedPendingApproval(t, m, remote.ID)
	seen := make(map[string]error)
	check(t, m.RecoverLocal(ctx, func(id string, err error) {
		if _, duplicate := seen[id]; duplicate {
			t.Errorf("duplicate notification for %s", id)
		}
		seen[id] = err
		if err == nil {
			if summary, er := m.SessionSummary(ctx, id, "ask"); er != nil || !summary.Verified || summary.Run.ApprovalID != result.ApprovalID {
				t.Errorf("unusable recovery notification: %+v %v", summary, er)
			}
		}
	}))
	if len(seen) != 2 || seen[pending.ID] != nil || !errors.Is(seen[bad.ID], ErrIndexCorrupt) {
		t.Fatal(seen)
	}
	if m.slots[pending.ID].engine == nil || m.slots[pending.ID].runner == nil {
		t.Fatal("pending approval not recovered")
	}
	for _, w := range []Workspace{empty, idle, bad, remote} {
		if s := m.slots[w.ID]; s.engine != nil || s.runner != nil {
			t.Fatalf("unexpected activation for %s", w.ID)
		}
	}
	if _, err := m.SessionPage(ctx, remote.ID, app.Page{}); err != nil || connections.Load() != 1 {
		t.Fatal("implicit remote connection", connections.Load(), err)
	}
	if _, err := m.SessionPage(ctx, bad.ID, app.Page{}); !errors.Is(err, ErrIndexCorrupt) {
		t.Fatal("corrupt index treated as empty", err)
	}
	if data, err := os.ReadFile(badFile); err != nil || !bytes.Equal(data, garbage) {
		t.Fatal("damaged index overwritten", err)
	}
	if list, err := os.ReadDir(badDir); err != nil || len(list) != 1 {
		t.Fatal("opened writer against damaged index", list, err)
	}
	e := engine(t, m, pending)
	approvals, err := e.Approvals().Pending(ctx, "bot:alt")
	if err != nil || len(approvals) != 1 || approvals[0].ID != result.ApprovalID || calls.Load() != 1 {
		t.Fatal("approval replayed or lost", approvals, calls.Load(), err)
	}
	if _, err := os.Stat(filepath.Join(pending.Root, "note.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("executed unapproved tool", err)
	}
}

func seedPendingApproval(t *testing.T, m *Manager, id string) {
	t.Helper()
	dir, err := m.indexDir(id)
	check(t, err)
	db, err := store.Open(t.Context(), dir)
	check(t, err)
	defer db.Close()
	check(t, db.Transact(t.Context(), false, func(tx *store.Tx) error {
		return tx.RecordPut("approvals", "p", []byte(`{"ID":"p","RunID":"r","State":"Pending","Version":1}`))
	}))
}

func TestRecoverLocalPeerAndLostReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	started := make(chan struct{})
	var dispatches atomic.Int32
	model := core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		if dispatches.Add(1) == 1 {
			close(started)
		}
		<-ctx.Done()
		return core.Reply{}, ctx.Err()
	})
	m := manager(t, Config{DataDir: t.TempDir(), Engine: app.Config{Model: model}})
	w := register(t, m, OpenInput{Root: t.TempDir()})
	dir, err := m.indexDir(w.ID)
	check(t, err)
	peer, err := app.Open(ctx, app.Config{DataDir: dir, Model: model})
	check(t, err)
	defer peer.Close()
	s, err := peer.Sessions().Create(ctx, app.SessionConfig{ID: "peer"})
	check(t, err)
	run, err := s.Send(ctx, "once")
	check(t, err)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(t, m.RecoverLocal(ctx, nil))
	if slot := m.slots[w.ID]; slot.engine != nil || slot.runner != nil {
		t.Fatal("opened a workspace owned by a live peer")
	}
	got, err := m.SessionSummary(ctx, w.ID, s.ID)
	check(t, err)
	if got.Run.ID != run.ID || got.Run.State != "Running" || got.Verified {
		t.Fatal(got)
	}
	check(t, peer.Close()) // leave the in-flight model dispatch without a receipt
	check(t, m.RecoverLocal(ctx, nil))
	e := m.slots[w.ID].engine
	if e == nil {
		t.Fatal("lost dispatch not recovered")
	}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Unknown" || dispatches.Load() != 1 {
		t.Fatalf("model dispatch repeated or dropped: %+v %v, calls %d", result, err, dispatches.Load())
	}
	check(t, m.RecoverLocal(ctx, func(string, error) { t.Error("second recovery for a warm engine") }))
	if e != engine(t, m, w) {
		t.Fatal("engine replaced")
	}
}

func TestRecoverLocalQueuedReplacement(t *testing.T) {
	ctx := t.Context()
	m := manager(t, Config{DataDir: t.TempDir()})
	w := register(t, m, OpenInput{Root: t.TempDir()})
	seedPendingApproval(t, m, w.ID)
	file, err := m.probeRecovery(ctx, w.ID)
	check(t, err)
	if file == nil {
		t.Fatal("approval did not enter recovery queue")
	}
	dir, err := m.indexDir(w.ID)
	check(t, err)
	path := filepath.Join(dir, "quail.db")
	contents, err := os.ReadFile(path)
	check(t, err)
	check(t, os.Rename(path, path+".previous"))
	check(t, os.WriteFile(path, contents, 0600))
	check(t, m.begin(ctx))
	defer m.active.Done()
	if _, _, err := m.acquireSlot(ctx, w.ID, true, false, file); !errors.Is(err, ErrIndexUnavailable) || m.slots[w.ID].runner != nil {
		t.Fatal("background acquisition followed a replaced database", err)
	}
}

func TestRecoverLocalConcurrentForeground(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	m := manager(t, Config{DataDir: t.TempDir()})
	w := register(t, m, OpenInput{Root: t.TempDir()})
	seedPendingApproval(t, m, w.ID)
	var wg sync.WaitGroup
	engines := make(chan *app.Engine, 6)
	for range cap(engines) {
		wg.Go(func() {
			e, err := m.Engine(ctx, w.ID)
			if err != nil {
				t.Error(err)
			}
			engines <- e
		})
		wg.Go(func() {
			if err := m.RecoverLocal(ctx, nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(engines)
	for e := range engines {
		if e == nil || e != m.slots[w.ID].engine {
			t.Fatal("concurrent activation used two engines")
		}
	}
}

func TestRecoverLocalCancelAndClose(t *testing.T) {
	for _, closing := range []bool{false, true} {
		m := manager(t, Config{DataDir: t.TempDir()})
		w := register(t, m, OpenInput{Root: t.TempDir()})
		seedPendingApproval(t, m, w.ID)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		m.mu.Lock()
		m.foreground++ // simulate a foreground acquisition holding priority
		m.mu.Unlock()
		done := make(chan error, 1)
		go func() { done <- m.RecoverLocal(ctx, nil) }()
		for {
			m.mu.Lock()
			waiting := m.idle != nil
			m.mu.Unlock()
			if waiting {
				break
			}
			select {
			case <-ctx.Done():
				cancel()
				t.Fatal("recovery did not yield to foreground")
			case <-time.After(time.Millisecond):
			}
		}
		if closing {
			check(t, m.Close())
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || m.slots[w.ID].engine != nil {
			t.Fatal("background work outlived cancellation", err)
		}
		if closing && !errors.Is(m.RecoverLocal(t.Context(), nil), os.ErrClosed) {
			t.Fatal("accepted recovery after close")
		}
	}
}
