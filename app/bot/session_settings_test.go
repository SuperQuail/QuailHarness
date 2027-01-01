package bot

import (
	"context"
	"sync"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// hostSettings is the settings the host will inject through app.Config.
type hostSettings struct {
	mu sync.Mutex
	d  app.SessionConfig
}

func (h *hostSettings) defaults(context.Context, string) (app.SessionConfig, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.d, nil
}

func (h *hostSettings) set(d app.SessionConfig) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.d = d
}

// settingsFixture opens one workspace engine whose host settings shape every new
// session, and a Bot service that dispatches into it.
func settingsFixture(t *testing.T, decide, worker core.LanguageModel, defaults app.SessionConfig) (*Service, *app.Engine, *hostSettings) {
	t.Helper()
	root := t.TempDir()
	settings := &hostSettings{d: defaults}
	engine, err := app.Open(t.Context(), app.Config{
		Root:            root,
		DataDir:         t.TempDir(),
		Model:           worker,
		Mode:            core.WorkspaceWrite,
		Toolset:         toolset.Coding(),
		SessionDefaults: settings.defaults,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	})
	target := Target{ID: "web", Name: "前端", ProjectID: "pay", Root: root, Mode: core.WorkspaceWrite}
	cfg := Config{
		DataDir:   t.TempDir(),
		Model:     decide,
		Principal: "one",
		Targets:   func(context.Context) ([]Target, error) { return []Target{target}, nil },
		Engine: func(context.Context, string) (*app.Engine, error) {
			return engine, nil
		},
	}
	return openTest(t, cfg), engine, settings
}

func dispatchDecision(jobs string) core.ModelFunc {
	return func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: `{"action":"dispatch","jobs":[` + jobs + `]}`}, nil
	}
}

// A dispatched item runs as a real new session that carries the host settings.
func TestDispatchUsesHostSettings(t *testing.T) {
	worker := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: "inspected"}, nil
	})
	s, engine, _ := settingsFixture(t, dispatchDecision(`{"workspace_id":"web","text":"检查按钮样式"}`), worker, app.SessionConfig{
		Mode:    core.ReadOnly,
		Toolset: toolset.ReadOnly(),
	})
	reply := send(t, s, Request{Key: "turn-1", Text: "让前端检查按钮样式", Mode: core.ReadOnly})
	if len(reply.Items) != 1 || reply.Items[0].State == "Failed" {
		t.Fatalf("dispatch refused: %+v", reply)
	}
	item := reply.Items[0]
	if result := wait(t, engine, item); result.State != "Succeeded" || result.Text != "inspected" {
		t.Fatal(result)
	}
	session, err := engine.Sessions().Get(t.Context(), item.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if session.ModelID != "host" {
		t.Fatalf("session model %q", session.ModelID)
	}
	run, err := engine.Runs().Status(t.Context(), item.RunID)
	if err != nil {
		t.Fatal(err)
	}
	// The settings ceiling is read-only, so the dispatch may not write.
	if lease, err := engine.Lease(t.Context(), run.TaskID); err != nil || lease.Mode != core.ReadOnly {
		t.Fatalf("dispatch ran with %q, %v", lease.Mode, err)
	}
}

// Read-only settings stop a write dispatch instead of raising its permission.
func TestSettingsDenyBotWrite(t *testing.T) {
	worker := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: "changed"}, nil
	})
	s, engine, _ := settingsFixture(t, dispatchDecision(`{"workspace_id":"web","text":"修按钮"}`), worker, app.SessionConfig{Mode: core.ReadOnly, Toolset: toolset.Coding()})
	reply := send(t, s, Request{Key: "turn-1", Text: "让前端修按钮", Mode: core.WorkspaceWrite})
	if len(reply.Items) != 1 || reply.Items[0].State != "Failed" || reply.Items[0].WaitReason == "" || reply.Items[0].RunID != "" {
		t.Fatalf("write dispatch under read-only settings: %+v", reply)
	}
	page, err := engine.Sessions().List(t.Context(), "", app.Page{})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("refused dispatch created a session: %v, %v", page, err)
	}
	// Once the settings permit writing, the same item is admitted.
	settings, engine2, _ := settingsFixture(t, dispatchDecision(`{"workspace_id":"web","text":"修按钮"}`), worker, app.SessionConfig{Mode: core.WorkspaceWrite, Toolset: toolset.Coding()})
	allowed := send(t, settings, Request{Key: "turn-2", Text: "让前端修按钮", Mode: core.WorkspaceWrite})
	if len(allowed.Items) != 1 || allowed.Items[0].State == "Failed" {
		t.Fatalf("write dispatch refused: %+v", allowed)
	}
	if result := wait(t, engine2, allowed.Items[0]); result.State != "Succeeded" {
		t.Fatal(result)
	}
	if run, err := engine2.Runs().Status(t.Context(), allowed.Items[0].RunID); err != nil {
		t.Fatal(err)
	} else if lease, err := engine2.Lease(t.Context(), run.TaskID); err != nil || lease.Mode != core.WorkspaceWrite {
		t.Fatalf("allowed dispatch ran with %q, %v", lease.Mode, err)
	}
}

// Replaying the same Bot request returns the stored reply and runs nothing new.
func TestDispatchReplayKeepsReceipt(t *testing.T) {
	var calls int
	worker := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		calls++
		return core.Reply{Text: "inspected"}, nil
	})
	s, engine, settings := settingsFixture(t, dispatchDecision(`{"workspace_id":"web","text":"检查按钮样式"}`), worker, app.SessionConfig{Mode: core.ReadOnly, Toolset: toolset.ReadOnly()})
	in := Request{Key: "turn-1", Text: "让前端检查按钮样式", Mode: core.ReadOnly}
	first := send(t, s, in)
	if len(first.Items) != 1 {
		t.Fatal(first)
	}
	item := first.Items[0]
	if result := wait(t, engine, item); result.State != "Succeeded" {
		t.Fatal(result)
	}
	// The settings move on after the dispatch.
	settings.set(app.SessionConfig{Mode: core.WorkspaceWrite, Toolset: toolset.Coding()})
	replay := send(t, s, in)
	if len(replay.Items) != 1 || replay.Items[0].SessionID != item.SessionID || replay.Items[0].RunID != item.RunID {
		t.Fatalf("replay %+v; want %+v", replay, item)
	}
	if calls != 1 {
		t.Fatalf("replay ran the worker again: %d calls", calls)
	}
	page, err := engine.Sessions().List(t.Context(), "", app.Page{})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("replay created a session: %v, %v", page, err)
	}
}
