package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestRunWatchRejectsBindingAndGap(t *testing.T) {
	for _, mode := range []string{"missing", "foreign", "transient"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			e := mustOpen(t, Config{Model: answerModel("ok")})
			s := mustCreate(t, e, SessionConfig{})
			res, err := s.Chat(ctx, "ask")
			if err != nil || res.State != "Succeeded" {
				t.Fatal(res.State, err)
			}
			if err := e.update(ctx, func(tx Transaction) error {
				bucket, key := "events:"+res.RunID, fmt.Sprintf("%020d", 1)
				if mode == "missing" {
					return tx.Delete(bucket, key)
				}
				ev, err := get[Event](tx, bucket, key)
				if err != nil {
					return err
				}
				if mode == "foreign" {
					ev.RunID = "other"
				} else {
					ev.Persistent = false
				}
				return put(tx, bucket, key, ev)
			}); err != nil {
				t.Fatal(err)
			}
			n := 0
			err = e.WatchRun(ctx, res.RunID, 0, func(Event) error { n++; return nil })
			if !errors.Is(err, core.ErrCursorExpired) || n != 0 {
				t.Fatalf("expected expired cursor before any event, got %d events, %v", n, err)
			}
		})
	}
}

type snapshotProbe struct {
	Store
	views atomic.Int32
}

type snapshotCountKey struct{}

func (p *snapshotProbe) View(ctx context.Context, f func(Reader) error) error {
	if ctx.Value(snapshotCountKey{}) != nil {
		p.views.Add(1)
	}
	return p.Store.View(ctx, f)
}

type snapshotKeysOnly struct{ Reader }

func (snapshotKeysOnly) List(bucket string) (map[string][]byte, error) {
	return nil, fmt.Errorf("full read of %s", bucket)
}

func (r snapshotKeysOnly) Get(bucket, key string) ([]byte, error) {
	if bucket == "messages" || strings.HasPrefix(bucket, "events:") {
		return nil, fmt.Errorf("unexpected history read of %s", bucket)
	}
	return r.Reader.Get(bucket, key)
}

func TestRunSnapshotKeyedReads(t *testing.T) {
	ctx := t.Context()
	st := NewMemoryStore()
	e := mustOpen(t, Config{Store: st, Model: answerModel("ok")})
	s := mustCreate(t, e, SessionConfig{})
	res, err := s.Chat(ctx, "ask")
	if err != nil || res.State != "Succeeded" {
		t.Fatal(res.State, err)
	}
	empty := mustCreate(t, e, SessionConfig{})
	if err := st.View(ctx, func(r Reader) error {
		for sid, want := range map[string]string{s.ID: res.RunID, empty.ID: ""} {
			row, err := sessionView(r, sid)
			if err != nil {
				return err
			}
			got, err := e.runSnapshot(snapshotKeysOnly{r}, row)
			if err != nil || got.ID != want {
				return fmt.Errorf("run snapshot got %q want %q: %v", got.ID, want, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRunSnapshotPage(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("SQLite=%t", local), func(t *testing.T) {
			ctx := t.Context()
			st := NewMemoryStore()
			if local {
				var err error
				st, err = OpenSQLite(ctx, t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { _ = st.(io.Closer).Close() })
			probe := &snapshotProbe{Store: st}
			e := mustOpen(t, Config{Store: probe, Model: answerModel("reply")})
			s := mustCreate(t, e, SessionConfig{})
			res, err := s.Chat(ctx, "ask")
			if err != nil || res.State != "Succeeded" {
				t.Fatal(res.State, err)
			}
			r, err := e.Runs().Status(ctx, res.RunID)
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.DisplayTimelinePage(context.WithValue(ctx, snapshotCountKey{}, true), "", 1)
			if err != nil || len(p.Messages) != 1 || p.Messages[0].Text != "reply" || p.Previous == "" {
				t.Fatal("invalid timeline", err)
			}
			if n := probe.views.Load(); n != 1 {
				t.Errorf("latest page needed %d read transactions", n)
			}
			if p.Snapshot == nil || p.Snapshot.Run != r || p.Snapshot.Session.ID != s.ID {
				t.Errorf("page must bind run %s, task %s and cursor %d in the transcript snapshot", r.ID, r.TaskID, r.Cursor)
			}
			prior, err := s.DisplayTimelinePage(ctx, p.Previous, 1)
			if err != nil || prior.Snapshot != nil {
				t.Fatal("older page replaced live state", err)
			}
		})
	}
}

func TestRunSnapshotCommitReplayAndRestart(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	_, runner := gitFixture(t)
	git := &gitStartupProbe{Runner: runner}
	var modelCalls atomic.Int32
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		modelCalls.Add(1)
		return calls.generate(ctx, req)
	}), Runner: git, GitTools: true, Policy: core.AuthorizeFunc(permitForTest)}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "w"})
	if snap, err := s.RunSnapshot(ctx); err != nil || snap.ID != "" || snap.ContextUsage != nil || snap.TodoPlan != nil {
		t.Fatal("nonempty new session", snap, err)
	}
	r, err := s.Send(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	parent := calls.next(t, ctx, false)
	before, err := s.RunSnapshot(ctx)
	if err != nil || before.ID != r.ID || before.State != "Running" || before.TaskID != r.TaskID {
		t.Fatal(before, err)
	}
	gitCount := func() int32 { return git.roots.Load() + git.scans.Load() + git.other.Load() }
	initialGit, initialModel := gitCount(), modelCalls.Load()
	usage := ContextUsage{Version: 1, RequestID: "req-1", TurnID: "turn-1", ModelID: "host", UsedTokens: 10000, Window: 128000, Reserve: 1024, Soft: 100000, Hard: 126976, Source: ContextEstimate}
	if before.ContextUsage != nil {
		usage.Version += before.ContextUsage.Version
	}
	plan := TodoPlan{Version: 1, Items: []TodoItem{{ID: "check", Text: "复核", Status: TodoInProgress}}}
	write := func(u ContextUsage, p TodoPlan, abort bool) error {
		return e.update(ctx, func(tx Transaction) error {
			row, err := get[runRow](tx, "runs", r.ID)
			if err != nil {
				return err
			}
			if err := saveContextUsage(tx, &row, r.TaskID, u); err != nil {
				return err
			}
			if err := saveTodoPlan(tx, &row, p); err != nil {
				return err
			}
			if abort {
				return io.ErrUnexpectedEOF
			}
			return nil
		})
	}
	if err := write(usage, plan, true); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("rollback fixture", err)
	}
	if got, err := s.RunSnapshot(ctx); err != nil || got.Cursor != before.Cursor || got.TodoPlan != nil {
		t.Fatal("rolled back cursor or checklist escaped", got, err)
	}
	if err := write(usage, plan, false); err != nil {
		t.Fatal(err)
	}
	late, err := s.DisplayTimelinePage(ctx, "", 1)
	if err != nil || late.Snapshot == nil || late.Snapshot.Cursor != before.Cursor+2 || late.Snapshot.ContextUsage == nil || *late.Snapshot.ContextUsage != usage || late.Snapshot.TodoPlan == nil || late.Snapshot.TodoPlan.Version != 1 {
		t.Fatal("inconsistent first snapshot", late.Snapshot, err)
	}
	usage.Version++
	usage.UsedTokens, usage.Source = 22000, ContextMeasured
	if err := write(usage, plan, false); !errors.Is(err, core.ErrConflict) {
		t.Fatal("duplicate plan must roll back the whole update", err)
	}
	plan.Version++
	plan.Items[0].Status = TodoCompleted
	if err := write(usage, plan, false); err != nil {
		t.Fatal(err)
	}
	if err := write(*late.Snapshot.ContextUsage, *late.Snapshot.TodoPlan, false); !errors.Is(err, core.ErrConflict) {
		t.Fatal("late reading accepted", err)
	}
	snap, err := s.RunSnapshot(ctx)
	if err != nil || snap.Cursor != before.Cursor+4 || snap.Version != before.Version || snap.ContextUsage == nil || *snap.ContextUsage != usage || snap.TodoPlan == nil || snap.TodoPlan.Version != 2 || snap.TodoPlan.Items[0] != plan.Items[0] {
		t.Fatal("latest values", snap, err)
	}
	if only, err := e.RunUpdatesOnly(ctx, r.ID, before.Cursor, snap.Cursor); err != nil || !only {
		t.Fatal("expected inline-only SQLite range", err)
	}
	if only, err := e.RunUpdatesOnly(ctx, r.ID, 0, snap.Cursor); err != nil || only {
		t.Fatal("mixed updates suppressed", err)
	}
	n := 0
	err = e.WatchRun(ctx, r.ID, late.Snapshot.Cursor, func(ev Event) error {
		n++
		if ev.Version != snap.Version || ev.TaskID != r.TaskID || ev.Seq != late.Snapshot.Cursor+int64(n) {
			t.Fatal("wrong event binding", ev)
		}
		switch n {
		case 1:
			var v ContextUsage
			if ev.Kind != "context.usage" || json.Unmarshal(ev.Data, &v) != nil || v != *snap.ContextUsage {
				t.Fatal("usage replay diverged", ev)
			}
		case 2:
			var v TodoPlan
			if ev.Kind != "todo.updated" || json.Unmarshal(ev.Data, &v) != nil || v.Version != snap.TodoPlan.Version || len(v.Items) != 1 || v.Items[0] != snap.TodoPlan.Items[0] {
				t.Fatal("plan replay diverged", ev)
			}
			return io.EOF
		}
		return nil
	})
	if !errors.Is(err, io.EOF) || n != 2 || gitCount() != initialGit || modelCalls.Load() != initialModel || initialGit == 0 || initialModel != 1 {
		t.Fatal("extra side effects", n, err, gitCount(), modelCalls.Load())
	}
	t.Logf("delta cursor=%d version=%d extra Git=%d model=%d", snap.Cursor-before.Cursor, snap.Version-before.Version, gitCount()-initialGit, modelCalls.Load()-initialModel)
	parent.answer <- core.Reply{Text: "answer"}
	if done, err := e.Runs().Wait(ctx, r.ID); err != nil || done.State != "Succeeded" {
		t.Fatal(done.State, err)
	}
	finished, err := s.RunSnapshot(ctx)
	if err != nil || finished.State != "Succeeded" || finished.TodoPlan == nil || finished.TodoPlan.Version != 2 {
		t.Fatal("lost terminal checklist", finished, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.DisplayTimelinePage(ctx, "", 1)
	if err != nil || page.Snapshot == nil || page.Snapshot.Run != finished.Run || page.Snapshot.TodoPlan == nil || page.Snapshot.TodoPlan.Items[0] != plan.Items[0] || page.Snapshot.ContextUsage == nil || *page.Snapshot.ContextUsage != usage {
		t.Fatal("SQLite restart lost snapshot", page.Snapshot, err)
	}
	next, err := s.Send(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}
	nextCall := calls.next(t, ctx, false)
	if got, err := s.RunSnapshot(ctx); err != nil || got.ID != next.ID || got.TaskID == r.TaskID || got.TodoPlan != nil || got.ContextUsage != nil && got.ContextUsage.RequestID == usage.RequestID {
		t.Fatal("new run inherited previous task", got, err)
	}
	nextCall.answer <- core.Reply{Text: "ok"}
	if _, err := e.Runs().Wait(ctx, next.ID); err != nil {
		t.Fatal(err)
	}
	current, err := s.RunSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(current.Session.Version)); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{contextUsageBucket, todoPlanBucket} {
		if _, err := read[any](ctx, e, bucket, r.TaskID); !errors.Is(err, core.ErrNotFound) {
			t.Fatal("deleted session retained", bucket, err)
		}
	}
}
