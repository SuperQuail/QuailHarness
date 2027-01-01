package bot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func ignorePreview(Preview) error { return nil }

func TestCancelledTurnCannotRestart(t *testing.T) {
	cfg, _, _ := fixture(t, nil)
	var calls atomic.Int32
	entered := make(chan struct{})
	cfg.Model = decisionModel(func(ctx context.Context, _ core.Request, _ func(core.Delta) error) (core.Reply, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
		}
		return core.Reply{Text: `{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"}]}`}, nil
	})
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	s := openTest(t, cfg)
	db := &transientTurnFailure{Store: s.db, commit: true}
	s.db = db
	in := Request{Key: "one", Text: "让前端修按钮"}
	done := make(chan error, 1)
	go func() {
		_, err := s.Interact(ctx, in, ignorePreview)
		done <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel := Control{Key: "stop", RunID: in.Key, Version: 1, Action: "cancel"}
	peer := openTest(t, cfg)
	if _, err := peer.EditTurn(ctx, cancel); !errors.Is(err, core.ErrConflict) {
		t.Fatal("another process took over a running draft", err)
	}
	if _, err := peer.Interact(ctx, Request{Key: in.Key}, ignorePreview); !errors.Is(err, core.ErrBusy) {
		t.Fatal("second writer stole the model request", err)
	}
	duplicate := cancel
	duplicate.Key = in.Key
	if _, err := s.EditTurn(ctx, duplicate); !errors.Is(err, core.ErrConflict) {
		t.Fatal("send key reused for control", err)
	}
	db.once.Store(true)
	if p, err := s.EditTurn(ctx, cancel); !errors.Is(err, io.ErrUnexpectedEOF) || p.State != "" {
		t.Fatal("acknowledged a stop before committing it", p, err)
	}
	if p, err := s.ActiveTurn(ctx); err != nil || p == nil || p.State != "Running" || p.RunID != in.Key || p.Version != 1 {
		t.Fatal("uncommitted stop changed the active request", p, err)
	}
	if p, err := s.EditTurn(ctx, cancel); err != nil || p.State != "Cancelled" {
		t.Fatal(p, err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, cfg)
	if p, err := s.EditTurn(ctx, cancel); err != nil || p.State != "Cancelled" || p.Version != 2 {
		t.Fatal(p, err)
	}
	for _, retry := range []Request{in, {Key: in.Key}, {Key: in.Key, Text: "@web 修按钮"}} {
		if _, err := s.Interact(ctx, retry, ignorePreview); !errors.Is(err, context.Canceled) {
			t.Fatal("restarted cancelled request", err)
		}
	}
	if _, err := s.Send(ctx, in); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled key reusable through Send", err)
	}
	if _, err := s.Send(ctx, Request{Key: cancel.Key, Text: "@web 修按钮"}); !errors.Is(err, core.ErrConflict) {
		t.Fatal("control key reused for dispatch", err)
	}
	cancel.Action, cancel.Text = "append", "changed"
	if _, err := s.EditTurn(ctx, cancel); !errors.Is(err, core.ErrConflict) {
		t.Fatal("control key reused for another action", err)
	}
	h, err := s.load(ctx)
	saved, _ := json.Marshal(h.Closed)
	if err != nil || len(h.Entries) != 0 || len(h.Turns) != 1 || !h.Turns[0].Stopped || h.Turns[0].Request != in || h.Turns[0].Reply.Text != "" || h.Active != nil || strings.Contains(string(saved), in.Text) || calls.Load() != 1 {
		t.Fatal("stopped input lost, leaked in receipt, or dispatched", err, calls.Load())
	}
}

func TestEditedDispatchRequiresLatestAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name, edit, job, target string
	}{
		{"stale", "改为让后端查日志", `{"workspace_id":"web","text":"修按钮"}`, ""},
		{"ambiguous", "先等等", `{"workspace_id":"web","text":"修按钮"}`, ""},
		{"mixed", "改为让后端查日志", `{"workspace_id":"web","text":"修按钮"},{"workspace_id":"api","text":"查日志"}`, ""},
		{"replacement", "改为让后端查日志", `{"workspace_id":"api","text":"查日志"}`, "api"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _, _ := fixture(t, nil)
			var calls atomic.Int32
			started := make(chan struct{})
			cfg.Model = decisionModel(func(ctx context.Context, _ core.Request, _ func(core.Delta) error) (core.Reply, error) {
				if calls.Add(1) == 1 {
					close(started)
					<-ctx.Done()
					return core.Reply{}, ctx.Err()
				}
				return core.Reply{Text: `{"action":"dispatch","jobs":[` + tc.job + `]}`}, nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			s := openTest(t, cfg)
			in := Request{Key: "request", Text: "让前端修按钮"}
			done := make(chan error, 1)
			go func() {
				_, err := s.Interact(ctx, in, ignorePreview)
				done <- err
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			change := Control{RunID: in.Key, Version: 1, Key: "change", Action: "append", Text: tc.edit}
			if _, err := s.EditTurn(ctx, change); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if p, err := s.EditTurn(ctx, change); err != nil || p.Version != 2 {
				t.Fatal("lost completed edit receipt", p, err)
			}
			if _, err := s.Interact(ctx, in, ignorePreview); err != nil || calls.Load() != 2 {
				t.Fatal("repeated generation", calls.Load(), err)
			}
			items, err := s.List(ctx)
			if err != nil || tc.target == "" && len(items) != 0 || tc.target != "" && (len(items) != 1 || items[0].WorkspaceID != tc.target || items[0].RunID == "") {
				t.Fatal("incorrect dispatch", items, err)
			}
		})
	}
}

type transientTurnFailure struct {
	app.Store
	commit bool
	once   atomic.Bool
}

func (db *transientTurnFailure) View(ctx context.Context, fn func(app.Reader) error) error {
	if !db.commit && db.once.Swap(false) {
		return io.ErrUnexpectedEOF
	}
	return db.Store.View(ctx, fn)
}

type failedCommit struct {
	app.Transaction
	once *atomic.Bool
}

func (tx failedCommit) Put(bucket, key string, data []byte) error {
	if bucket == "bot" && key == "thread" && tx.once.Swap(false) {
		return io.ErrUnexpectedEOF
	}
	return tx.Transaction.Put(bucket, key, data)
}

func (db *transientTurnFailure) Update(ctx context.Context, fn func(app.Transaction) error) error {
	if !db.commit {
		return db.Store.Update(ctx, fn)
	}
	return db.Store.Update(ctx, func(tx app.Transaction) error { return fn(failedCommit{tx, &db.once}) })
}

func (db *transientTurnFailure) Close() error { return db.Store.(io.Closer).Close() }

func TestProducerStoreFailureRequiresNewRequest(t *testing.T) {
	t.Run("read", func(t *testing.T) { testProducerRecovery(t, false) })
	t.Run("commit", func(t *testing.T) { testProducerRecovery(t, true) })
}

func testProducerRecovery(t *testing.T, commit bool) {
	cfg, _, _ := fixture(t, nil)
	var calls atomic.Int32
	var db *transientTurnFailure
	cfg.Model = decisionModel(func(context.Context, core.Request, func(core.Delta) error) (core.Reply, error) {
		if calls.Add(1) == 1 {
			// Fail once either before the commit callback starts or inside it.
			db.once.Store(true)
		}
		return core.Reply{Text: `{"action":"chat","answer":"ok"}`}, nil
	})
	s := openTest(t, cfg)
	db = &transientTurnFailure{Store: s.db, commit: commit}
	s.db = db
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	in := Request{Key: "request", Text: "hello"}
	if _, err := s.Interact(ctx, in, ignorePreview); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	p, err := s.ActiveTurn(ctx)
	if err != nil || p != nil || calls.Load() != 1 {
		t.Fatal("failed producer left an active turn", p, err)
	}
	if _, err = s.Interact(ctx, in, ignorePreview); !errors.Is(err, context.Canceled) {
		t.Fatal("repeated a failed generation", err)
	}
	if got, err := s.Interact(ctx, Request{Key: "new", Text: "again"}, ignorePreview); err != nil || got.Text != "ok" || calls.Load() != 2 {
		t.Fatal("dead producer retained", got, err, calls.Load())
	}
}
