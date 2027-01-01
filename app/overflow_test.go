package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

func primeOverflowHistory(t *testing.T, ctx context.Context, s *Session) {
	t.Helper()
	for _, text := range []string{"first ask", "second ask", "third ask"} {
		r, err := s.Chat(ctx, text)
		if err != nil || r.State != "Succeeded" {
			t.Fatalf("prime %q: %+v %v", text, r, err)
		}
	}
}

func TestContextOverflowForcesEmergencyCompactionAndRetry(t *testing.T) {
	ctx := integrationContext(t)
	big := strings.Repeat("甲", 2000)
	var summaries, overflowCalls atomic.Int32
	var overflowSent atomic.Bool
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			if len(req.Tools) != 0 {
				return core.Reply{}, core.ErrConflict
			}
			return core.Reply{Text: "HANDOFF", Usage: costUsage(30, 5, 2)}, nil
		}
		last := req.Messages[len(req.Messages)-1].Text
		switch last {
		case "first ask":
			return core.Reply{Text: big, Usage: costUsage(20, 10, 1)}, nil
		case "overflow me":
			if overflowSent.CompareAndSwap(false, true) {
				overflowCalls.Add(1)
				return core.Reply{Usage: costUsage(100, 0, 7)}, fmt.Errorf("%w: provider says too long", core.ErrContextOverflow)
			}
			return core.Reply{Text: "recovered", Usage: costUsage(40, 5, 1)}, nil
		}
		return core.Reply{Text: "ok", Usage: costUsage(20, 10, 1)}, nil
	})
	e := mustOpen(t, Config{Model: model})
	s := mustCreate(t, e, SessionConfig{})
	primeOverflowHistory(t, ctx, s)
	r, err := s.Chat(ctx, "overflow me")
	if err != nil || r.State != "Succeeded" || r.Text != "recovered" {
		t.Fatalf("result: %+v err=%v", r, err)
	}
	if summaries.Load() != 1 || overflowCalls.Load() != 1 {
		t.Fatalf("summaries=%d overflow calls=%d", summaries.Load(), overflowCalls.Load())
	}
	if r.Compaction == nil || r.CompactionInfo == nil {
		t.Fatalf("missing compaction result: %+v", r)
	}
	info := r.CompactionInfo
	if info.Trigger != "auto" || info.Count != 6 || info.Through != 2 || info.Usage.Calls != 1 || number(info.Usage.InputTokens) != 30 {
		t.Fatalf("compaction info: %+v", info)
	}
	if info.TokensBefore <= info.TokensAfter {
		t.Fatalf("compaction did not shrink: %+v", info)
	}
	if r.Usage.Calls != 3 {
		t.Fatalf("run usage calls = %d, want failed dispatch + summary + retry", r.Usage.Calls)
	}
	receipts, err := e.UsageRecords(ctx, r.RunID, Page{})
	if err != nil || len(receipts.Items) != 3 {
		t.Fatal(receipts, err)
	}
	var failed int
	for _, receipt := range receipts.Items {
		if receipt.Outcome == "failed" {
			failed++
			if number(receipt.InputTokens) != 100 {
				t.Fatalf("failed dispatch usage = %+v", receipt)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("failed dispatch receipts = %d", failed)
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	want := []string{"run.started", "context.usage", "model.started", "model.completed", "context.compaction.started", "context.usage", "model.started", "model.completed", "context.usage", "context.compacted", "context.usage", "model.started", "context.usage", "model.completed", "run.finished"}
	if !slices.Equal(allEventKinds(events), want) {
		t.Fatalf("event sequence:\n got %v\nwant %v", allEventKinds(events), want)
	}
	msgs, err := s.Messages(ctx, Page{})
	if err != nil || len(msgs.Items) != 8 || msgs.Items[6].Text != "overflow me" || msgs.Items[7].Text != "recovered" || msgs.Items[1].Text != big {
		t.Fatalf("raw history: %d %v", len(msgs.Items), err)
	}
}

func TestAppOverflowIsBoundedAndPreservesTranscript(t *testing.T) {
	ctx := integrationContext(t)
	big := strings.Repeat("甲", 2000)
	var summaries, overflowCalls atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "HANDOFF"}, nil
		}
		last := req.Messages[len(req.Messages)-1].Text
		if last == "first ask" {
			return core.Reply{Text: big}, nil
		}
		if last == "overflow me" {
			overflowCalls.Add(1)
			return core.Reply{}, fmt.Errorf("%w", core.ErrContextOverflow)
		}
		return core.Reply{Text: "ok"}, nil
	})
	e := mustOpen(t, Config{Model: model})
	s := mustCreate(t, e, SessionConfig{})
	primeOverflowHistory(t, ctx, s)
	r, err := s.Chat(ctx, "overflow me")
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "Failed" || !strings.Contains(r.Reason, core.ErrContextOverflow.Error()) {
		t.Fatalf("result: %+v", r)
	}
	if summaries.Load() != 1 || overflowCalls.Load() != 2 {
		t.Fatalf("summaries=%d overflow calls=%d", summaries.Load(), overflowCalls.Load())
	}
	msgs, err := s.Messages(ctx, Page{})
	if err != nil || len(msgs.Items) != 6 {
		t.Fatalf("failed overflow rewrote raw history: %d %v", len(msgs.Items), err)
	}
}

func TestAppAutomaticSummaryOverflowDoesNotRecurse(t *testing.T) {
	ctx := integrationContext(t)
	var summaries atomic.Int32
	old := strings.Repeat("甲", 1700)
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{}, fmt.Errorf("%w", core.ErrContextOverflow)
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: old}, nil
		}
		return core.Reply{Text: "continued"}, nil
	})
	e := mustOpen(t, Config{Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.State != "Succeeded" || r.Text != "continued" || r.Compaction != nil || summaries.Load() != 1 {
		t.Fatal(r, err, summaries.Load())
	}
	if r.Usage.Calls != 2 {
		t.Fatalf("run usage calls = %d, want failed summary + answer", r.Usage.Calls)
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.started", "context.compaction.failed"}) {
		t.Fatalf("compaction events = %v", got)
	}
}

func TestAppManualCompactionSummaryOverflowReturnsError(t *testing.T) {
	ctx := integrationContext(t)
	var summaries atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{}, fmt.Errorf("%w", core.ErrContextOverflow)
		}
		return core.Reply{Text: "answer"}, nil
	})
	e := mustOpen(t, Config{Model: model})
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.Chat(ctx, "original"); err != nil {
		t.Fatal(err)
	}
	_, err := e.Context().Compact(ctx, s.ID, Expect(s.Version))
	if err == nil || !strings.Contains(err.Error(), core.ErrContextOverflow.Error()) {
		t.Fatalf("manual compaction err = %v", err)
	}
	if summaries.Load() != 1 {
		t.Fatalf("manual compaction retried the summary: %d", summaries.Load())
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.Busy != "" {
		t.Fatal(row, err)
	}
}
