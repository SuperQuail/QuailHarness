package app

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestContextAnchorPersistsAcrossTasksAndSkipsSummaryCalls(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("旧", 1500)
	var summaries atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "handoff", Usage: costUsage(20, 5, 0)}, nil
		}
		last := req.Messages[len(req.Messages)-1].Text
		switch last {
		case "first":
			return core.Reply{Text: old, Usage: costUsage(1900, 5, 0)}, nil
		case "second":
			return core.Reply{Text: "done", Usage: costUsage(100, 5, 0)}, nil
		}
		return core.Reply{}, fmt.Errorf("unexpected non-summary request %q", last)
	})
	cfg := Config{DataDir: t.TempDir(), Model: model, ContextWindow: 2048}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	first, err := s.Chat(ctx, "first")
	if err != nil || first.State != "Succeeded" || first.Compaction != nil {
		t.Fatalf("first task: %+v err=%v", first, err)
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.ContextAnchor == nil || row.ContextAnchor.Key != "host" || row.ContextAnchor.Actual != 1900 || row.ContextAnchor.Estimate <= 0 {
		t.Fatalf("first completed anchor: %+v %v", row.ContextAnchor, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The second task inherits the measured 1900-token context and must cross
	// the window threshold without the raw estimate doing so. If the anchor
	// were also applied to the summary request, that request would exceed the
	// hard window and this task would fail with core: limit.
	second, err := s.Chat(ctx, "second")
	if err != nil || second.State != "Succeeded" || second.Compaction == nil || second.CompactionInfo == nil {
		t.Fatalf("second task did not reuse the cross-task anchor: %+v err=%v", second, err)
	}
	if summaries.Load() < 1 {
		t.Fatal("summary calls did not run")
	}
	row, err = read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.ContextAnchor == nil || row.ContextAnchor.Key != "host" || row.ContextAnchor.Actual != 100 {
		t.Fatalf("last completed run did not save its new anchor: %+v %v", row.ContextAnchor, err)
	}
}

func TestContextAnchorInvalidatesOnModelSwitch(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("旧", 1500)
	var summaries, hostCalls, otherCalls atomic.Int32
	hostModel := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		hostCalls.Add(1)
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "host handoff"}, nil
		}
		if req.Messages[len(req.Messages)-1].Text == "first" {
			return core.Reply{Text: old, Usage: costUsage(1900, 5, 0)}, nil
		}
		return core.Reply{Text: "host reply", Usage: costUsage(100, 5, 0)}, nil
	})
	otherModel := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		otherCalls.Add(1)
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "other handoff"}, nil
		}
		return core.Reply{Text: "other reply", Usage: costUsage(1900, 5, 0)}, nil
	})
	models := ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
		switch id {
		case "host":
			return hostModel, nil
		case "other":
			return otherModel, nil
		}
		return nil, core.ErrNotFound
	})
	e := mustOpen(t, Config{Models: models, ModelID: "host", ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "first"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	changeModel := func(id string) {
		t.Helper()
		if err := e.update(ctx, func(tx Transaction) error {
			row, err := get[sessionRow](tx, "sessions", s.ID)
			if err != nil {
				return err
			}
			row.ModelID = id
			return put(tx, "sessions", s.ID, row)
		}); err != nil {
			t.Fatal(err)
		}
	}
	changeModel("other")
	other, err := s.Chat(ctx, "switched")
	if err != nil || other.State != "Succeeded" || other.Compaction != nil || other.CompactionInfo != nil {
		t.Fatalf("host anchor leaked across a model switch: %+v err=%v", other, err)
	}
	if summaries.Load() != 0 || otherCalls.Load() == 0 {
		t.Fatalf("old-model anchor was applied after switch: summaries=%d other calls=%d", summaries.Load(), otherCalls.Load())
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.ContextAnchor == nil || row.ContextAnchor.Key != "other" || row.ContextAnchor.Actual != 1900 {
		t.Fatalf("new model anchor: %+v %v", row.ContextAnchor, err)
	}
	changeModel("host")
	back, err := s.Chat(ctx, "back to host")
	if err != nil || back.State != "Succeeded" || back.Compaction != nil || back.CompactionInfo != nil {
		t.Fatalf("other-model anchor leaked back to host: %+v err=%v", back, err)
	}
	if summaries.Load() != 0 {
		t.Fatal("summary calls ran for a foreign model anchor")
	}
	row, err = read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.ContextAnchor == nil || row.ContextAnchor.Key != "host" || row.ContextAnchor.Actual != 100 {
		t.Fatalf("anchor after switching back: %+v %v", row.ContextAnchor, err)
	}
}

func TestContextAnchorInvalidatedByForkAndEdit(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("旧", 1500)
	var summaries atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "handoff"}, nil
		}
		if req.Messages[len(req.Messages)-1].Text == "first" {
			return core.Reply{Text: old, Usage: costUsage(1900, 5, 0)}, nil
		}
		return core.Reply{Text: "done", Usage: costUsage(100, 5, 0)}, nil
	})
	e := mustOpen(t, Config{Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "first"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	xs, err := s.Messages(ctx, Page{})
	if err != nil || len(xs.Items) != 2 {
		t.Fatal(xs, err)
	}
	branch, err := s.Fork(ctx, xs.Items[len(xs.Items)-1].ForkPoint, Key("anchor-fork"))
	if err != nil {
		t.Fatal(err)
	}
	branchRow, err := read[sessionRow](ctx, e, "sessions", branch.ID)
	if err != nil || branchRow.ContextAnchor != nil {
		t.Fatalf("fork inherited the parent anchor: %+v %v", branchRow.ContextAnchor, err)
	}
	if _, err := e.EditMessage(ctx, s.ID, xs.Items[0].ID, "revised", Expect(xs.Items[0].ForkPoint.MessageVersion)); err != nil {
		t.Fatal(err)
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.ContextAnchor != nil {
		t.Fatalf("edit kept the old anchor: %+v %v", row.ContextAnchor, err)
	}
	// The edited context still has the old long reply, so only the stale
	// anchor could cross the auto-compaction threshold here.
	fresh, err := e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if edited, err := fresh.Chat(ctx, "after edit"); err != nil || edited.State != "Succeeded" || edited.Compaction != nil {
		t.Fatalf("edit reused the stale anchor: %+v err=%v", edited, err)
	}
	if summaries.Load() != 0 {
		t.Fatal("stale anchor triggered a summary after edit")
	}
}
