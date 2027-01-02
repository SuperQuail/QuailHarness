package app

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Capture only committed states. Reopening one of these snapshots simulates a
// crash between two real transactions without races, sleeps or a clean shutdown
// mutating the state we want to test.
type restartStore struct {
	*recordStore
	mu        sync.Mutex
	snapshots []Store
}

func newRestartStore() *restartStore {
	return &restartStore{recordStore: NewMemoryStore().(*recordStore)}
}

func (s *restartStore) Update(ctx context.Context, fn func(Transaction) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.recordStore.Update(ctx, fn); err != nil {
		return err
	}
	copy := NewMemoryStore().(*recordStore)
	for b, rows := range s.memory {
		copy.memory[b] = make(map[string][]byte, len(rows))
		for k, v := range rows {
			copy.memory[b][k] = bytes.Clone(v)
		}
	}
	s.snapshots = append(s.snapshots, copy)
	return nil
}

// Call after Close has joined the original engine's workers.
func (s *restartStore) first(t *testing.T, match func(Reader) bool) Store {
	t.Helper()
	for _, snapshot := range s.snapshots {
		var found bool
		if err := snapshot.View(t.Context(), func(r Reader) error { found = match(r); return nil }); err != nil {
			t.Fatal(err)
		}
		if found {
			return snapshot
		}
	}
	t.Fatal("expected commit boundary was never reached")
	return nil
}

func TestRestartRunningToolIsUnknownAndNeverRedispatched(t *testing.T) {
	ctx := integrationContext(t)
	store := newRestartStore()
	var models, dispatches atomic.Int32
	cfg := Config{Store: store, Mode: core.WorkspaceWrite, Toolset: toolset.Only("write_file"),
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			if models.Add(1) == 1 {
				return core.Reply{Calls: []core.ProposedCall{callForTest("write", "write_file", `{"path":"note","content":"hello"}`)}}, nil
			}
			return core.Reply{Text: "done"}, nil
		}),
		Runner: core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
			dispatches.Add(1)
			return raw(map[string]bool{"written": true}), nil
		}),
	}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	done, err := s.Chat(ctx, "write")
	if err != nil || done.State != "Succeeded" || dispatches.Load() != 1 || models.Load() != 2 {
		t.Fatalf("original run: %+v %v", done, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	var callID string
	cfg.Store = store.first(t, func(r Reader) bool {
		calls, err := rows[callRow](r, "tool_calls")
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || calls[0].Result.State != "Running" {
			return false
		}
		callID = calls[0].Result.CallID
		return true
	})
	reopened := mustOpen(t, cfg)
	result, err := reopened.Runs().Wait(ctx, done.RunID)
	if err != nil || result.State != "Unknown" {
		t.Fatalf("lost in-flight tool outcome: %+v %v", result, err)
	}
	call, err := reopened.Tools().Result(ctx, callID)
	if err != nil || call.State != "Unknown" || call.ActionID == "" {
		t.Fatalf("missing reconciliation identity: %+v %v", call, err)
	}
	if dispatches.Load() != 1 || models.Load() != 2 {
		t.Fatalf("redispatched after restart: tools=%d models=%d", dispatches.Load(), models.Load())
	}
}

func TestRestartSettledTextDoesNotRegenerate(t *testing.T) {
	ctx := integrationContext(t)
	store := newRestartStore()
	var calls atomic.Int32
	cfg := Config{Store: store, Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		calls.Add(1)
		return core.Reply{Text: "the saved answer"}, nil
	})}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	done, err := s.Chat(ctx, "question", Key("original"))
	if err != nil || done.State != "Succeeded" || done.Message == nil {
		t.Fatalf("original run: %+v %v", done, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Store = store.first(t, func(r Reader) bool {
		events, err := rows[Event](r, "events:"+done.RunID)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			if ev.Kind == "model.completed" {
				return true
			}
		}
		return false
	})
	reopened := mustOpen(t, cfg)
	recovered, err := reopened.Runs().Wait(ctx, done.RunID)
	if err != nil || recovered.State != "Succeeded" || recovered.Text != done.Text || recovered.Message == nil || recovered.Message.ID != done.Message.ID || recovered.Usage.Calls != 1 {
		t.Fatalf("lost settled reply: %+v, %v", recovered, err)
	}
	session, err := reopened.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := session.Chat(ctx, "question", Key("original"))
	if err != nil || again.RunID != done.RunID || calls.Load() != 1 {
		t.Fatalf("replay: %+v calls=%d err=%v", again, calls.Load(), err)
	}
	history, err := session.Messages(ctx, Page{})
	if err != nil || len(history.Items) != 2 || history.Items[1].ID != done.Message.ID {
		t.Fatalf("transcript: %+v, %v", history, err)
	}
}

func TestRestartDuringHistoryAppendReusesMessageIDs(t *testing.T) {
	ctx := integrationContext(t)
	store := newRestartStore()
	var calls atomic.Int32
	var committed []core.Message
	var atAppend Store
	history := HistoryFuncs{
		Load: func(context.Context, string) ([]core.Message, error) {
			return append([]core.Message(nil), committed...), nil
		},
		Save: func(_ context.Context, _ string, messages []core.Message) error {
			if len(messages) != 2 || messages[0].ID == "" || messages[1].ID == "" {
				return core.ErrInvalid
			}
			if committed != nil {
				if !reflect.DeepEqual(committed, messages) {
					return core.ErrConflict
				}
				return nil
			}
			committed = append([]core.Message(nil), messages...)
			// The host has committed its transcript. The local engine has
			// not yet received an acknowledgment for this append.
			store.mu.Lock()
			atAppend = store.snapshots[len(store.snapshots)-1]
			store.mu.Unlock()
			return nil
		},
	}
	cfg := Config{Store: store, History: history, Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		calls.Add(1)
		return core.Reply{Text: "external answer"}, nil
	})}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	done, err := s.Chat(ctx, "question")
	if err != nil || done.State != "Succeeded" || done.Message == nil {
		t.Fatalf("original run: %+v %v", done, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if atAppend == nil {
		t.Fatal("host append never ran")
	}
	if err := atAppend.View(ctx, func(r Reader) error {
		run, err := get[runRow](r, "runs", done.RunID)
		if err == nil && run.State != "Committing" {
			t.Errorf("missing durable commit intent: %s", run.State)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cfg.Store = atAppend
	reopened := mustOpen(t, cfg)
	got, err := reopened.Runs().Wait(ctx, done.RunID)
	if err != nil || got.State != "Succeeded" || got.Message == nil || got.Message.ID != done.Message.ID || calls.Load() != 1 {
		t.Fatalf("recovered commit: %+v model calls=%d err=%v", got, calls.Load(), err)
	}
	if len(committed) != 2 || committed[0].RunID != done.RunID || committed[1].ID != got.Message.ID {
		t.Fatalf("host transcript: %+v", committed)
	}
}
