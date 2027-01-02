package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func fixture(t *testing.T, worker core.LanguageModel) (Config, map[string]*app.Engine, []Target) {
	t.Helper()
	if worker == nil {
		worker = core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			return core.Reply{Text: "private result"}, nil
		})
	}
	engines := map[string]*app.Engine{}
	ts := []Target{{ID: "web", Name: "前端", ProjectID: "pay", Mode: core.WorkspaceWrite}, {ID: "api", Name: "后端", ProjectID: "server", Host: "dev"}, {ID: "bad", Name: "断线", ProjectID: "pay"}}
	for i := range ts[:2] {
		ts[i].Root = t.TempDir()
		e, err := app.Open(t.Context(), app.Config{Root: ts[i].Root, DataDir: t.TempDir(), Model: worker, Mode: core.WorkspaceWrite})
		if err != nil {
			t.Fatal(err)
		}
		engines[ts[i].ID] = e
		t.Cleanup(func() {
			if err := e.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	cfg := Config{DataDir: t.TempDir(), Principal: "one", Targets: func(context.Context) ([]Target, error) { return ts, nil }, Engine: func(_ context.Context, id string) (*app.Engine, error) {
		if engines[id] == nil {
			return nil, errors.New("private connection details")
		}
		return engines[id], nil
	}}
	return cfg, engines, ts
}
func openTest(t *testing.T, cfg Config) *Service {
	t.Helper()
	s, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}
func send(t *testing.T, s *Service, in Request) Reply {
	t.Helper()
	r, err := s.Send(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func wait(t *testing.T, e *app.Engine, it Item) app.RunResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r, err := e.Runs().Wait(ctx, it.RunID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestContinuousControl(t *testing.T) {
	started := make(chan struct{}, 4)
	cfg, engines, _ := fixture(t, core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		started <- struct{}{}
		<-ctx.Done()
		return core.Reply{}, ctx.Err()
	}))
	s := openTest(t, cfg)
	ctx := t.Context()
	r := send(t, s, Request{Key: "batch", Text: "@pay/前端 修按钮\n@api 只查日志\n@bad 调查", Mode: core.WorkspaceWrite})
	if len(r.Items) != 3 || r.Items[2].State != "Failed" || r.Items[2].SessionID != "" {
		t.Fatalf("%+v", r)
	}
	for _, it := range r.Items[:2] {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("worker did not start", it)
		}
		if it.RunID == "" || it.SessionID == "" || it.TaskID == "" || it.Version != 1 {
			t.Fatal(it)
		}
	}
	for _, it := range r.Items[:2] {
		lease, err := engines[it.WorkspaceID].Lease(ctx, it.TaskID)
		if err != nil || lease.Mode != it.Mode {
			t.Fatal(lease, err)
		}
	}
	if r.Items[0].Mode != core.WorkspaceWrite || r.Items[1].Mode != core.ReadOnly {
		t.Fatal(r)
	}
	if conflict := send(t, s, Request{Key: "busy", WorkspaceID: "web", Text: "second writer", Mode: core.WorkspaceWrite}); conflict.Items[0].State != "Failed" {
		t.Fatal(conflict)
	}
	if more := send(t, s, Request{Key: "more", Text: "@web 检查"}); more.Items[0].SessionID == r.Items[0].SessionID || more.Items[0].Number != 4+1 {
		t.Fatal(more)
	}
	it := r.Items[0]
	action := func(name string) {
		t.Helper()
		in := Control{Key: name, ItemID: it.ID, Version: it.Version, Action: name, Text: "extra", RunID: it.RunID}
		next, err := s.Control(ctx, in)
		if err != nil || next.Version != it.Version+1 {
			t.Fatal(name, next, err)
		}
		again, err := s.Control(ctx, in)
		if err != nil || again != next {
			t.Fatal(again, err)
		}
		in.Text = "changed"
		if _, err = s.Control(ctx, in); !errors.Is(err, core.ErrConflict) {
			t.Fatal(err)
		}
		it = next
	}
	if _, err := s.Control(ctx, Control{Key: "unknown", ItemID: it.ID, Version: it.Version, Action: "unknown"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("unsupported control accepted", err)
	}
	action("append")
	if it.State != "Running" {
		t.Fatal("append did not leave the run active", it)
	}
	action("takeover")
	if it.Owner != "user" {
		t.Fatal(it)
	}
	if _, err := s.Control(ctx, Control{Key: "blocked", ItemID: it.ID, Version: it.Version, Action: "cancel"}); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	action("handback")
	if old, err := s.Control(ctx, Control{Key: "late", ItemID: it.ID, Version: 1, Action: "cancel"}); !errors.Is(err, core.ErrConflict) || old.Version != it.Version {
		t.Fatal(old, err)
	}
	action("cancel")
	if res := wait(t, engines["web"], it); res.State != "Cancelled" {
		t.Fatal(res)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, cfg)
	items, err := s.List(ctx)
	if err != nil || items[0].State != "Cancelled" || items[1].State != "Running" || items[0].Version != it.Version {
		t.Fatal(items, err)
	}
}

func TestRoutingIsolationAndPreview(t *testing.T) {
	cfg, engines, ts := fixture(t, nil)
	ctx := t.Context()
	calls := 0
	cfg.Model = core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		calls++
		raw, _ := json.Marshal(r)
		if strings.Contains(string(raw), "private result") || strings.Contains(string(raw), ts[0].Root) {
			t.Errorf("unexpected disclosure: %s", raw)
		}
		switch r.Messages[len(r.Messages)-1].Text {
		case "你好":
			return core.Reply{Text: `{"action":"chat","answer":"你好呀"}`}, nil
		case "继续聊天":
			if len(r.Messages) != 3 || r.Messages[1].Text != "你好呀" {
				t.Fatal(r.Messages)
			}
			return core.Reply{Text: `{"action":"chat","answer":"好的"}`}, nil
		case "让前端修按钮，再让后端检查超时，只查原因别改代码":
			return core.Reply{Text: `{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"},{"workspace_id":"api","text":"检查超时，只查原因别改代码"}]}`}, nil
		default:
			return core.Reply{Text: `{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"}]}`}, nil
		}
	})
	s := openTest(t, cfg)
	for _, text := range []string{"你好", "继续聊天"} {
		if r := send(t, s, Request{Key: text, Text: text}); len(r.Items) != 0 || r.Text == "" {
			t.Fatal(r)
		}
	}
	in := Request{Key: "work", Text: "让前端修按钮，再让后端检查超时，只查原因别改代码", Mode: core.WorkspaceWrite}
	r := send(t, s, in)
	if len(r.Items) != 2 {
		t.Fatal(r)
	}
	for i, it := range r.Items {
		e := engines[it.WorkspaceID]
		if res := wait(t, e, it); res.State != "Succeeded" {
			t.Fatal(res)
		}
		session, err := e.Sessions().Get(ctx, it.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		page, err := session.Messages(ctx, app.Page{})
		if err != nil || len(page.Items) != 2 || page.Items[0].Text != []string{"修按钮", "检查超时，只查原因别改代码"}[i] {
			t.Fatal(page, err)
		}
	}
	before := calls
	for _, text := range []string{"哪些还在跑？", "现在什么情况，汇总三个结果", "进度"} {
		if status := send(t, s, Request{Key: text, Text: text}); len(status.Items) != 2 || status.Items[0].State != "Succeeded" {
			t.Fatal(status)
		}
	}
	if preview := send(t, s, Request{Key: "delete", Text: "删掉刚才的 01"}); len(preview.Delete) != 1 || preview.Delete[0].SessionIDs[0] != r.Items[0].SessionID {
		t.Fatal(preview)
	}
	if preview := send(t, s, Request{Key: "project", Text: "删除 pay 项目已结束的会话"}); len(preview.Delete) != 2 || !preview.Delete[0].FinishedOnly {
		t.Fatal(preview)
	}
	selected := DeleteScope{WorkspaceID: "web", SessionIDs: []string{r.Items[0].SessionID}}
	if got, err := s.PreviewDelete(ctx, selected); err != nil || len(got) != 1 || got[0].SessionIDs[0] != selected.SessionIDs[0] {
		t.Fatal(got, err)
	}
	if got, err := s.PreviewDelete(ctx, DeleteScope{ProjectID: "pay", FinishedOnly: true}); err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if _, err := s.PreviewDelete(ctx, DeleteScope{WorkspaceID: "web"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := engines["web"].Sessions().Get(ctx, selected.SessionIDs[0]); err != nil {
		t.Fatal(err)
	}
	if again := send(t, s, in); again.Items[0].RunID != r.Items[0].RunID || calls != before {
		t.Fatal(again, calls)
	}
	in.Text = "changed"
	if _, err := s.Send(ctx, in); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	for i, text := range []string{"前端如何修按钮", "让后端修按钮", "让前端不要修按钮", "让前端修按钮，只查原因", "检查别的", "批准前端修按钮"} {
		if res := send(t, s, Request{Key: fmt.Sprint(i), Text: text}); len(res.Items) > 0 {
			t.Fatal(text, res)
		}
	}
	ts[1].Name = "前端"
	if res := send(t, s, Request{Key: "ambiguous", Text: "让前端修按钮"}); len(res.Items) > 0 || len(res.Choices) < 2 {
		t.Fatal(res)
	}
	ts[0].Grant = "changed"
	items, err := s.List(ctx)
	if err != nil || items[0].State != "Restricted" || items[0].RunID != "" {
		t.Fatal(items, err)
	}
	history, err := s.History(ctx)
	if err != nil || history[2].Reply.Items[0].SessionID != "" || history[0].Reply.Text != "你好呀" {
		t.Fatal(history, err)
	}
}

func TestConcurrentReplayAndRecovery(t *testing.T) {
	var count atomic.Int32
	cfg, engines, ts := fixture(t, core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		count.Add(1)
		return core.Reply{Text: "ok"}, nil
	}))
	cfg.TotalBudget = app.Budget{Calls: 3}
	ts[0].Budget = cfg.TotalBudget
	a, b := openTest(t, cfg), openTest(t, cfg)
	ctx := t.Context()
	in := Request{Key: "same", Text: "inspect", WorkspaceID: "web"}
	var wg sync.WaitGroup
	for _, s := range []*Service{a, b} {
		wg.Go(func() {
			if _, err := s.Send(ctx, in); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	h, err := a.load(ctx)
	if err != nil || len(h.Entries) != 1 {
		t.Fatal(h, err)
	}
	it := h.Entries[0].Item
	if res := wait(t, engines["web"], it); res.State != "Succeeded" {
		t.Fatal(res)
	}
	// Crash after the target transaction and before publishing its receipt.
	h.Turns[0].Reply = Reply{}
	h.Entries[0].Item.RunID = ""
	h.Entries[0].Item.SessionID = ""
	h.Entries[0].Item.State = "Pending"
	if err := a.save(ctx, &h); err != nil {
		t.Fatal(err)
	}
	c := openTest(t, cfg)
	again := send(t, c, in)
	if again.Items[0].RunID != it.RunID || count.Load() != 1 {
		t.Fatal(again, count.Load())
	}
	in.Key = "over"
	if r := send(t, c, in); r.Items[0].State != "Failed" {
		t.Fatal(r)
	}
	page, err := engines["web"].Sessions().List(ctx, "pay", app.Page{})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	manual, err := engines["web"].Sessions().Create(ctx, app.SessionConfig{Scope: "web"})
	if err != nil {
		t.Fatal(err)
	}
	scopes, err := c.PreviewDelete(ctx, DeleteScope{WorkspaceID: "web", SessionIDs: []string{manual.ID, it.SessionID}})
	if err != nil || len(scopes) != 1 || scopes[0].Versions[manual.ID] != manual.Version {
		t.Fatal(scopes, err)
	}
	scopes[0].Versions[manual.ID]++
	if _, err := c.PreviewDelete(ctx, scopes[0]); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	preview := send(t, c, Request{Key: "preview", Text: "删除会话 01"})
	if len(preview.Delete) != 1 || preview.Delete[0].Versions[it.SessionID] != page.Items[0].Version {
		t.Fatal(preview)
	}
	if _, err := engines["web"].Sessions().Delete(ctx, it.SessionID, app.Expect(page.Items[0].Version)); err != nil {
		t.Fatal(err)
	}
	reopened := openTest(t, cfg)
	cards, err := reopened.List(ctx)
	if err != nil || cards[0].State != "Deleted" {
		t.Fatal(cards, err)
	}
	turns, err := reopened.History(ctx)
	if err != nil || turns[2].Reply.Delete[0].Versions[it.SessionID] != page.Items[0].Version {
		t.Fatal(turns, err)
	}
	if _, err := reopened.Control(ctx, Control{Key: "gone", Action: "takeover", ItemID: it.ID, Version: it.Version}); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	cfg.Principal = "other"
	other := openTest(t, cfg)
	history, err := other.History(ctx)
	if err != nil || len(history) != 0 {
		t.Fatal(history, err)
	}
}
