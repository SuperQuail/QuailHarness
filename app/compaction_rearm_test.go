package app

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

// A failed automatic summary must rearm from the conversation request, not
// from the smaller summary request that just failed. Otherwise the next loop
// still sees the full context above the stale threshold and repeats the
// summary until the automatic budget is exhausted.
func TestAutoSummaryFailureRearmsFromConversationContext(t *testing.T) {
	ctx := integrationContext(t)
	const window = 20000
	old := strings.Repeat("甲", 17200)
	var summaries atomic.Int32
	var fullTokens atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{}, context.DeadlineExceeded
		}
		if len(req.Messages) == 1 && req.Messages[0].Text == "original" {
			return core.Reply{Text: old}, nil
		}
		fullTokens.Store(int32(core.EstimateContextTokens(req)))
		if req.Messages[len(req.Messages)-1].Text != "next" {
			return core.Reply{}, core.ErrConflict
		}
		return core.Reply{Text: "continued"}, nil
	})
	e := mustOpen(t, Config{Model: model, ContextWindow: window})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatalf("first chat: %+v %v", first, err)
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.State != "Succeeded" || r.Text != "continued" {
		t.Fatalf("second chat: %+v %v", r, err)
	}
	if got := summaries.Load(); got != 1 {
		t.Fatalf("summary calls = %d, want exactly 1", got)
	}
	if got := int(fullTokens.Load()); got < core.CompactionThreshold(model, window) || got > window {
		t.Fatalf("continued request tokens = %d, want within [soft threshold, window]", got)
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.started", "context.compaction.failed"}) {
		t.Fatalf("compaction events = %v", got)
	}
}

// After a successful install the rearm baseline is the full next request.
// The large current input keeps that request above the soft threshold while
// the compacted message prefix alone is tiny, so a prefix-only rearm would
// immediately schedule another compaction attempt.
func TestInstalledCompactionRearmsFromFullNextRequest(t *testing.T) {
	ctx := integrationContext(t)
	const window = 20000
	old := strings.Repeat("甲", 1500)
	input := strings.Repeat("乙", 16900)
	var summaries atomic.Int32
	var fullTokens atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "handoff"}, nil
		}
		switch req.Messages[len(req.Messages)-1].Text {
		case "one":
			return core.Reply{Text: old}, nil
		case "two", "three":
			return core.Reply{Text: "ok"}, nil
		}
		fullTokens.Store(int32(core.EstimateContextTokens(req)))
		if req.Messages[len(req.Messages)-1].Text != input {
			return core.Reply{}, core.ErrConflict
		}
		return core.Reply{Text: "continued"}, nil
	})
	e := mustOpen(t, Config{Model: model, ContextWindow: window})
	s := mustCreate(t, e, SessionConfig{})
	for _, text := range []string{"one", "two", "three"} {
		if r, err := s.Chat(ctx, text); err != nil || r.State != "Succeeded" {
			t.Fatalf("prime %q: %+v %v", text, r, err)
		}
	}
	r, err := s.Chat(ctx, input)
	if err != nil || r.State != "Succeeded" || r.Text != "continued" || r.Compaction == nil {
		t.Fatalf("compacted chat: %+v %v", r, err)
	}
	if got := summaries.Load(); got != 1 {
		t.Fatalf("summary calls = %d, want exactly 1", got)
	}
	if got := int(fullTokens.Load()); got < core.CompactionThreshold(model, window) || got > window {
		t.Fatalf("post-install request tokens = %d, want within [soft threshold, window]", got)
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.started", "context.compacted"}) {
		t.Fatalf("compaction events = %v", got)
	}
}

// Install-stage skips (no_shrink and archive failure) must also rearm from the
// full next request. With a large current input, a prefix-only rearm lets the
// still-large request retry the same summary until the automatic budget is
// exhausted.
func TestInstallSkipRearmsFromFullNextRequest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		old     string
		archive bool
	}{
		{name: "no_shrink", old: "x"},
		{name: "archive", old: strings.Repeat("甲", 200), archive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := integrationContext(t)
			const window = 20000
			input := strings.Repeat("乙", 17000)
			var summaries atomic.Int32
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				if isSummary(req) {
					summaries.Add(1)
					if tc.archive {
						return core.Reply{Text: "handoff"}, nil
					}
					return core.Reply{Text: "ok"}, nil
				}
				if len(req.Messages) == 1 && req.Messages[0].Text == "original" {
					return core.Reply{Text: tc.old}, nil
				}
				if req.Messages[len(req.Messages)-1].Text != input {
					return core.Reply{}, core.ErrConflict
				}
				return core.Reply{Text: "continued"}, nil
			})
			cfg := Config{Model: model, ContextWindow: window}
			var store *archiveFailureStore
			if tc.archive {
				store = &archiveFailureStore{restartStore: newRestartStore()}
				cfg.Store = store
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{})
			if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
				t.Fatalf("first chat: %+v %v", first, err)
			}
			if tc.archive {
				store.fail.Store(true)
			}
			r, err := s.Chat(ctx, input)
			if tc.archive {
				store.fail.Store(false)
			}
			if err != nil || r.State != "Succeeded" || r.Text != "continued" || r.Compaction != nil {
				t.Fatalf("skipped chat: %+v %v", r, err)
			}
			if got := summaries.Load(); got != 1 {
				t.Fatalf("summary calls = %d, want exactly 1", got)
			}
			events := compactionTrace(t, ctx, e, r.RunID)
			wantKind, wantStage, wantReason := "context.compaction.skipped", "install", "no_shrink"
			if tc.archive {
				wantKind, wantStage, wantReason = "context.compaction.failed", "install", "archive"
			}
			if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.started", wantKind}) {
				t.Fatalf("compaction events = %v", got)
			}
			var stopped CompactionStopped
			if err := decode(compactionEvent(t, events, wantKind).Data, &stopped); err != nil ||
				stopped != (CompactionStopped{Trigger: "auto", Stage: wantStage, Reason: wantReason}) {
				t.Fatalf("stopped: %+v %v", stopped, err)
			}
		})
	}
}

func TestCompactionRearmPendingPersistsInFrameJSON(t *testing.T) {
	f := executionFrame{CompactionRearmPending: true, CompactionRearmAt: 1234}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var restored executionFrame
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !restored.CompactionRearmPending || restored.CompactionRearmAt != 1234 {
		t.Fatalf("restored frame = %+v", restored)
	}
}

// A restart after the failed summary must not re-derive the rearm from the
// summary request. The pending flag is part of the durable frame, so the
// recovered task rearms from its full request and continues once.
func TestCompactionRearmPendingSurvivesRestartAfterSummaryFailure(t *testing.T) {
	ctx := integrationContext(t)
	const window = 20000
	old := strings.Repeat("甲", 17200)
	store := newRestartStore()
	var summaries atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{}, context.DeadlineExceeded
		}
		if len(req.Messages) == 1 && req.Messages[0].Text == "original" {
			return core.Reply{Text: old}, nil
		}
		if req.Messages[len(req.Messages)-1].Text != "next" {
			return core.Reply{}, core.ErrConflict
		}
		return core.Reply{Text: "continued"}, nil
	})
	cfg := Config{Store: store, Model: model, ContextWindow: window}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatalf("first chat: %+v %v", first, err)
	}
	result, err := s.Chat(ctx, "next")
	if err != nil || result.State != "Succeeded" || result.Text != "continued" {
		t.Fatalf("second chat: %+v %v", result, err)
	}
	run, err := e.Runs().Status(ctx, result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	var atFailure Store
	for _, snapshot := range store.snapshots {
		var found bool
		if err := snapshot.View(ctx, func(r Reader) error {
			events, err := rows[Event](r, "events:"+result.RunID)
			if err != nil {
				return err
			}
			for _, ev := range events {
				if ev.Kind == "context.compaction.failed" {
					found = true
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if found {
			atFailure = snapshot
			break
		}
	}
	if atFailure == nil {
		t.Fatal("no committed snapshot after the failed summary")
	}
	if err := atFailure.View(ctx, func(r Reader) error {
		_, err := get[executionFrame](r, "frames", run.TaskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	summaries.Store(0)
	cfg.Store = atFailure
	reopened := mustOpen(t, cfg)
	recovered, err := reopened.Runs().Wait(ctx, result.RunID)
	if err != nil || recovered.State != "Succeeded" || recovered.Text != "continued" {
		t.Fatalf("recovered chat: %+v %v", recovered, err)
	}
	if got := summaries.Load(); got != 0 {
		t.Fatalf("restart repeated the failed summary %d times", got)
	}
}
