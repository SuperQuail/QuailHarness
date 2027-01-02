package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestNumberedFollowup(t *testing.T) {
	started := make(chan struct{}, 2)
	cfg, engines, targets := fixture(t, core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		started <- struct{}{}
		<-ctx.Done()
		return core.Reply{}, ctx.Err()
	}))
	cfg.Model = core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		t.Fatal("控制不应调用聊天模型")
		return core.Reply{}, nil
	})
	ctx := t.Context()
	s := openTest(t, cfg)
	batch := send(t, s, Request{Key: "batch", Text: "@web 检查页面\n@api 检查接口"})
	if !strings.Contains(batch.Text, "01 / 02") || len(batch.Items) != 2 {
		t.Fatal(batch)
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("worker timeout")
		}
	}
	it := batch.Items[1]
	runVersion := func() int64 {
		t.Helper()
		r, err := engines["api"].Runs().Status(ctx, it.RunID)
		if err != nil {
			t.Fatal(err)
		}
		return r.Version
	}
	before := runVersion()
	for _, text := range []string{"继续 02", "停止 2", "停止 002", "停止 02？", "停止 02 再停止 01", "给 02 追加 补测试，停止 01", "给 02 追加 补测试吗", "接手 99", "停止上一个"} {
		r := send(t, s, Request{Key: text, Text: text})
		if !strings.Contains(r.Text, "选择") || len(r.Items) != 2 {
			t.Fatal(text, r)
		}
	}
	targets[1].Actions = []string{"view"}
	if r := send(t, s, Request{Key: "denied", Text: "停止 02"}); !strings.Contains(r.Text, "未执行") {
		t.Fatal(r)
	}
	targets[1].Actions = nil
	if runVersion() != before {
		t.Fatal("unexpected control")
	}
	step := func(key, text, state, owner string, delta int64) Reply {
		t.Helper()
		r := send(t, s, Request{Key: key, Text: text})
		if len(r.Items) != 1 || r.Items[0].ID != it.ID || r.Items[0].Version != it.Version+delta || r.Items[0].Owner != owner || state != "" && r.Items[0].State != state || r.Items[0].SourceKey != "batch" {
			t.Fatal(text, r)
		}
		it = r.Items[0]
		return r
	}
	step("q", "02 的进度", "Running", "bot", 0)
	targets[1].Actions = []string{"view"}
	refused := step("no-append", "给 02 追加 补一个测试", "Running", "bot", 0)
	if !strings.Contains(refused.Text, "未执行") || runVersion() != before {
		t.Fatal("append bypassed permissions", refused)
	}
	targets[1].Actions = []string{"view", "append"}
	first := step("a", "给 02 追加 补一个测试", "Running", "bot", 1)
	v := runVersion()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, cfg)
	again := step("a", "给 02 追加 补一个测试", "Running", "bot", 0)
	if again.Text != first.Text || runVersion() != v || v != before+1 {
		t.Fatal(first, again, v, before)
	}
	if _, err := s.Send(ctx, Request{Key: "a", Text: "停止 02"}); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.Control(ctx, Control{Key: "old", ItemID: it.ID, Version: 1, Action: "cancel"}); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	// Simulate a crash after recording a command against an obsolete Run version.
	stale := Request{Key: "stale", Text: "给 02 追加 不应投递"}
	if err := s.write(ctx, func(h *thread) error {
		h.Pending = stale.Key
		h.Controls[stale.Key] = operation{Message: &stale, RunVersion: v - 1, Input: Control{
			Key: stale.Key, ItemID: it.ID, RunID: it.RunID, Version: it.Version, Action: "append", Text: "不应投递",
		}}
		return s.save(ctx, h)
	}); err != nil {
		t.Fatal(err)
	}
	if r := send(t, s, stale); !strings.Contains(r.Text, "未确认") || runVersion() != v {
		t.Fatal(r)
	}
	step("b", "给 02 追加：补一个测试", "Running", "bot", 1)
	targets[1].Actions = nil
	step("take", "接手 02", "Running", "user", 1)
	v = runVersion()
	blocked := step("blocked", "给 02 追加 不应执行", "Running", "user", 0)
	step("back", "交还 02", "Running", "bot", 1)
	if r := send(t, s, Request{Key: "blocked", Text: "给 02 追加 不应执行"}); r.Text != blocked.Text || runVersion() != v {
		t.Fatal(r)
	}
	step("stop", "停止 02", "", "bot", 1)
	if res := wait(t, engines["api"], it); res.State != "Cancelled" {
		t.Fatal(res)
	}
	if r := step("ended", "给 02 追加 旧任务", "", "bot", 0); !strings.Contains(r.Text, "未确认") {
		t.Fatal("accepted input on a stopped run", r)
	}
	items, err := s.List(ctx)
	if err != nil || len(items) != 2 || items[0].Version != 1 || items[1].State != "Cancelled" {
		t.Fatal(items, err)
	}
	history, err := s.History(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, turn := range history {
		counts[turn.Request.Key]++
	}
	if counts["a"] != 1 || counts["blocked"] != 1 || counts["stop"] != 1 {
		t.Fatal(counts)
	}
	h, err := s.load(ctx)
	if err != nil || h.Controls["a"].Input.Text != "补一个测试" || h.Controls["b"].Input.Text != "补一个测试" {
		t.Fatal(err, h.Controls)
	}
}
