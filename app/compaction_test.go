package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

func isSummary(req core.Request) bool {
	return len(req.Instructions) == 1 && req.Instructions[0].ID == "core.compaction"
}

func TestAutoSummaryBudgetAndBranches(t *testing.T) {
	for _, mode := range []string{"window", "budget", "calls"} {
		t.Run(mode, func(t *testing.T) {
			ctx := integrationContext(t)
			var summaries atomic.Int32
			old := strings.Repeat("旧", 850) + "用户更正为本地保存" + strings.Repeat("旧", 850)
			model := costTestModel{
				estimate: func(_ context.Context, r core.Request) (core.Usage, error) {
					if !isSummary(r) && len(r.Messages) > 1 && r.Messages[0].Text == "first" {
						return costUsage(1100, 10, 0), nil
					}
					return costUsage(40, 10, 0), nil
				},
				ModelFunc: func(_ context.Context, r core.Request) (core.Reply, error) {
					if isSummary(r) {
						summaries.Add(1)
						if len(r.Tools) != 0 || strings.Contains(r.Messages[0].Text, "continue now") {
							return core.Reply{}, core.ErrInvalid
						}
						if strings.Contains(r.Messages[0].Text, "用户更正为本地保存") || strings.Contains(r.Messages[0].Text, "仅本地") {
							return core.Reply{Text: "仅本地", Usage: costUsage(20, 5, 0)}, nil
						}
						return core.Reply{Text: "保留当前任务", Usage: costUsage(20, 5, 0)}, nil
					}
					last := r.Messages[len(r.Messages)-1].Text
					if last == "first" {
						// The measured context count is persisted across tasks, so
						// use a count that does not undercut the window threshold.
						return core.Reply{Text: old, Usage: costUsage(200, 5, 0)}, nil
					}
					if mode != "calls" && (!strings.Contains(r.Messages[0].Text, "仅本地") || len(r.Messages) != 2) {
						return core.Reply{}, core.ErrConflict
					}
					return core.Reply{Text: "ok", Usage: costUsage(20, 5, 0)}, nil
				}}
			cfg := Config{DataDir: t.TempDir(), Model: model, ContextWindow: 2048}
			limits := Budget{}
			if mode == "budget" {
				cfg.ContextWindow = 8000
				limits.Tokens = 1000
			}
			if mode == "calls" {
				limits.Calls = 1
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{Budget: limits})
			first, err := s.Chat(ctx, "first")
			if err != nil || first.State != "Succeeded" {
				t.Fatal(first.State, first.Reason, err)
			}
			result, err := s.Chat(ctx, "continue now", Key("second"))
			if err != nil || result.Text != "ok" {
				t.Fatal(result, err)
			}
			if mode == "calls" {
				if result.Compaction != nil || summaries.Load() != 0 {
					t.Fatal("spent last allowed call on summary")
				}
				return
			}
			if summaries.Load() < 1 || result.Compaction == nil || result.Usage.Calls != int64(summaries.Load())+1 {
				t.Fatal(result, summaries.Load())
			}
			receipts, err := e.UsageRecords(ctx, result.RunID, Page{})
			if err != nil || int64(len(receipts.Items)) != result.Usage.Calls {
				t.Fatal(receipts, err)
			}
			if err = e.Close(); err != nil {
				t.Fatal(err)
			}
			e = mustOpen(t, cfg)
			s, err = e.Sessions().Get(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			n := summaries.Load()
			replay, err := s.Chat(ctx, "continue now", Key("second"))
			if err != nil || replay.Compaction == nil || *replay.Compaction != *result.Compaction || summaries.Load() != n {
				t.Fatal(replay, err)
			}
			for _, point := range []core.ForkPoint{first.Message.ForkPoint, *result.Compaction} {
				b, err := s.Fork(ctx, point)
				if err != nil {
					t.Fatal(err)
				}
				original, err := b.Messages(ctx, Page{})
				if err != nil || len(original.Items) != 2 || original.Items[1].Text != old {
					t.Fatal("lost source history", err)
				}
				row, err := read[sessionRow](ctx, e, "sessions", b.ID)
				if err != nil {
					t.Fatal(err)
				}
				view, err := e.contextHistory(ctx, row)
				if err != nil || strings.Contains(view[0].Text, "仅本地") != (point.CheckpointID != "") {
					t.Fatal("wrong branch state", err)
				}
			}
			if summaries.Load() != n {
				t.Fatal("fork reran model")
			}
		})
	}
}

func TestFailedSummaryKeepsTranscript(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{Model: core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if isSummary(r) {
			return core.Reply{Text: "  "}, nil
		}
		return core.Reply{Text: "original"}, nil
	})})
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.Chat(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Context().Compact(ctx, s.ID, Expect(s.Version)); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.Busy != "" {
		t.Fatal(row, err)
	}
	view, err := e.contextHistory(ctx, row)
	if err != nil || len(view) != 2 || view[1].Text != "original" {
		t.Fatal(view, err)
	}
}

func TestAutoSummaryTransportFailureFallsBack(t *testing.T) {
	ctx := integrationContext(t)
	var summaries atomic.Int32
	old := strings.Repeat("甲", 1700)
	m := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{}, errors.New("summary transport failed")
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: old}, nil
		}
		if req.Messages[1].Text != old {
			return core.Reply{}, core.ErrConflict
		}
		return core.Reply{Text: "continued"}, nil
	})
	e := mustOpen(t, Config{Model: m, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.Chat(ctx, "original"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.Text != "continued" || r.Compaction != nil || summaries.Load() != 1 {
		t.Fatal(r, err)
	}
	if _, err := e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("a failed summary must not become durable", err)
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.started", "context.compaction.failed"}) {
		t.Fatalf("compaction events = %v", got)
	}
	var stopped CompactionStopped
	if err := decode(compactionEvent(t, events, "context.compaction.failed").Data, &stopped); err != nil || stopped != (CompactionStopped{Trigger: "auto", Stage: "summary", Reason: "model"}) {
		t.Fatalf("failed: %+v %v", stopped, err)
	}
	checkCompactionUsage(t, events, true)
	if r.CompactionInfo != nil || strings.Contains(string(raw(events)), "summary transport failed") {
		t.Fatal("transport failure produced a success or leaked error text")
	}
}

func TestAutoSummaryInvalidFallsBack(t *testing.T) {
	ctx := integrationContext(t)
	var summaries atomic.Int32
	old := strings.Repeat("甲", 1700)
	m := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "incomplete", StopReason: "length"}, nil
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: old}, nil
		}
		if req.Messages[1].Text != old {
			return core.Reply{}, core.ErrConflict
		}
		return core.Reply{Text: "continued"}, nil
	})
	e := mustOpen(t, Config{Model: m, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.Chat(ctx, "original"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.Text != "continued" || r.Compaction != nil || summaries.Load() != 1 || r.Usage.Calls != 2 {
		t.Fatal(r, err)
	}
	if _, err := e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.started", "context.compaction.failed"}) {
		t.Fatalf("compaction events = %v", got)
	}
	var started CompactionStarted
	if err := decode(compactionEvent(t, events, "context.compaction.started").Data, &started); err != nil || started.Trigger != "auto" || started.TotalChunks < 1 || started.Chunks != started.TotalChunks {
		t.Fatalf("started: %+v %v", started, err)
	}
	var stopped CompactionStopped
	if err := decode(compactionEvent(t, events, "context.compaction.failed").Data, &stopped); err != nil || stopped != (CompactionStopped{Trigger: "auto", Stage: "summary", Reason: "invalid"}) {
		t.Fatalf("failed: %+v %v", stopped, err)
	}
	if r.CompactionInfo != nil || strings.Contains(string(raw(events)), "incomplete") || strings.Contains(string(raw(events)), "甲") {
		t.Fatal("invalid summary produced a success or leaked text", r.CompactionInfo)
	}
}

func TestManualCompactionReceiptsAndEdit(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			calls.Add(1)
			return core.Reply{Text: "handoff"}, nil
		}
		return core.Reply{Text: "answer"}, nil
	})})
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.Chat(ctx, "original"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := e.Context().Compact(ctx, s.ID, Expect(s.Version), Key("manual")); err != nil {
			t.Fatal(err)
		}
	}
	run, err := e.Runs().ByKey(ctx, "manual")
	if err != nil || calls.Load() != 1 {
		t.Fatal(run, err)
	}
	bills, err := e.UsageRecords(ctx, run.ID, Page{})
	if err != nil || len(bills.Items) != 1 {
		t.Fatal(bills, err)
	}
	xs, err := s.Messages(ctx, Page{})
	if err != nil || len(xs.Items) != 2 || xs.Items[0].Text != "original" {
		t.Fatal(xs, err)
	}
	if _, err = e.EditMessage(ctx, s.ID, xs.Items[0].ID, "corrected", Expect(1)); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}
func compactionTrace(t *testing.T, ctx context.Context, e *Engine, runID string) []Event {
	t.Helper()
	page, err := e.Events().Trace(ctx, runID, Page{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if page.Next != "" {
		t.Fatal("compaction trace truncated")
	}
	return page.Items
}

func allEventKinds(events []Event) []string {
	kinds := make([]string, len(events))
	for i, event := range events {
		kinds[i] = event.Kind
	}
	return kinds
}

func compactionEventKinds(events []Event) []string {
	var kinds []string
	for _, event := range events {
		if strings.HasPrefix(event.Kind, "context.compact") {
			kinds = append(kinds, event.Kind)
		}
	}
	return kinds
}

func compactionEvent(t *testing.T, events []Event, kind string) Event {
	t.Helper()
	var found []Event
	for _, event := range events {
		if event.Kind == kind {
			found = append(found, event)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one %s, got %d in %v", kind, len(found), allEventKinds(events))
	}
	return found[0]
}

func TestAutoCompactionEventsAndResult(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("甲", 1700)
	const summaryText = "private summary handoff"
	var summaries atomic.Int32
	var e *Engine
	var prematureSuccess atomic.Bool
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			if run, err := e.Runs().ByKey(ctx, "auto-events"); err == nil {
				if page, err := e.Events().Trace(ctx, run.ID, Page{Limit: 200}); err == nil {
					for _, event := range page.Items {
						if event.Kind == "context.compacted" {
							prematureSuccess.Store(true)
						}
					}
				}
			}
			return core.Reply{Text: summaryText, Usage: costUsage(40, 8, 2)}, nil
		}
		if len(req.Messages) == 1 {
			// A realistic measured count preserves the window-threshold path;
			// the earlier 20-token report would now calibrate the next task.
			return core.Reply{Text: old, Usage: costUsage(200, 5, 1)}, nil
		}
		return core.Reply{Text: "continued", Usage: costUsage(30, 4, 1)}, nil
	})
	e = mustOpen(t, Config{Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	r, err := s.Chat(ctx, "next", Key("auto-events"))
	if err != nil || r.State != "Succeeded" || r.Text != "continued" {
		t.Fatal(r, err)
	}
	chunks := int(summaries.Load())
	if chunks < 1 || prematureSuccess.Load() {
		t.Fatal("summary calls", chunks, "premature success", prematureSuccess.Load())
	}
	if r.Compaction == nil || r.CompactionInfo == nil {
		t.Fatalf("missing compaction result: %+v", r)
	}
	info := r.CompactionInfo
	if info.Point != *r.Compaction || info.Trigger != "auto" || info.Count != 2 || info.Through != 2 {
		t.Fatalf("compaction info: %+v", info)
	}
	if info.TokensBefore <= info.TokensAfter || info.TokensAfter <= 0 {
		t.Fatalf("compaction did not shrink: %+v", info)
	}
	if info.Usage.Calls != int64(chunks) || number(info.Usage.InputTokens) != int64(chunks)*40 || number(info.Usage.OutputTokens) != int64(chunks)*8 {
		t.Fatalf("summary usage: %+v (chunks=%d)", info.Usage, chunks)
	}
	if r.Usage.Calls != int64(chunks)+1 {
		t.Fatalf("run usage calls = %d, want %d", r.Usage.Calls, chunks+1)
	}
	receipts, err := e.UsageRecords(ctx, r.RunID, Page{})
	if err != nil || len(receipts.Items) != chunks+1 {
		t.Fatalf("usage receipts = %d, err %v", len(receipts.Items), err)
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	checkCompactionUsage(t, events, true)
	want := []string{"run.started", "context.compaction.started", "context.usage"}
	for range chunks {
		want = append(want, "model.started", "model.completed")
	}
	want = append(want, "context.usage", "context.compacted", "context.usage", "model.started", "context.usage", "model.completed", "run.finished")
	if !slices.Equal(allEventKinds(events), want) {
		t.Fatalf("event sequence:\n got %v\nwant %v", allEventKinds(events), want)
	}
	var started CompactionStarted
	if err := decode(compactionEvent(t, events, "context.compaction.started").Data, &started); err != nil {
		t.Fatal(err)
	}
	if started.Trigger != "auto" || started.Count != 2 || started.Through != 2 || started.Chunks != chunks || started.TotalChunks != chunks || started.TokensBefore != info.TokensBefore {
		t.Fatalf("started: %+v", started)
	}
	var compacted CompactionResult
	if err := decode(compactionEvent(t, events, "context.compacted").Data, &compacted); err != nil {
		t.Fatal(err)
	}
	if compacted.Point != info.Point || compacted.Trigger != info.Trigger || compacted.Count != info.Count || compacted.Through != info.Through ||
		compacted.TokensBefore != info.TokensBefore || compacted.TokensAfter != info.TokensAfter ||
		compacted.Usage.Calls != info.Usage.Calls || number(compacted.Usage.InputTokens) != number(info.Usage.InputTokens) ||
		number(compacted.Usage.OutputTokens) != number(info.Usage.OutputTokens) {
		t.Fatalf("compacted event != result: %+v vs %+v", compacted, info)
	}
	serialized := string(raw(events))
	if strings.Contains(serialized, summaryText) || strings.Contains(serialized, "甲") {
		t.Fatal("event payload leaked transcript or summary text")
	}
}

func TestManualCompactionEventsAndResult(t *testing.T) {
	ctx := integrationContext(t)
	var summaries atomic.Int32
	e := mustOpen(t, Config{Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "manual handoff", Usage: costUsage(21, 7, 0)}, nil
		}
		return core.Reply{Text: "answer", Usage: costUsage(5, 1, 0)}, nil
	})})
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.Chat(ctx, "original"); err != nil {
		t.Fatal(err)
	}
	point, err := e.Context().Compact(ctx, s.ID, Expect(s.Version), Key("manual-events"))
	if err != nil {
		t.Fatal(err)
	}
	run, err := e.Runs().ByKey(ctx, "manual-events")
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Runs().Result(ctx, run.ID)
	if err != nil || result.State != "Succeeded" || result.Compaction == nil || result.CompactionInfo == nil {
		t.Fatalf("manual result: %+v %v", result, err)
	}
	if *result.Compaction != point || result.CompactionInfo.Point != point {
		t.Fatal(result.Compaction, result.CompactionInfo, point)
	}
	info := result.CompactionInfo
	if info.Trigger != "manual" || info.Count != 2 || info.Through != 2 {
		t.Fatalf("manual info: %+v", info)
	}
	if info.TokensBefore <= 0 || info.TokensAfter <= 0 {
		t.Fatalf("manual token estimates: %+v", info)
	}
	if info.Usage.Calls != 1 || number(info.Usage.InputTokens) != 21 || number(info.Usage.OutputTokens) != 7 || summaries.Load() != 1 {
		t.Fatalf("manual usage: %+v calls=%d", info.Usage, summaries.Load())
	}
	if result.Usage.Calls != 1 {
		t.Fatalf("manual run usage: %+v", result.Usage)
	}
	events := compactionTrace(t, ctx, e, run.ID)
	checkCompactionUsage(t, events, false)
	want := []string{"run.started", "context.compaction.started", "context.usage", "model.started", "model.completed", "context.usage", "context.compacted", "run.finished"}
	if !slices.Equal(allEventKinds(events), want) {
		t.Fatalf("event sequence:\n got %v\nwant %v", allEventKinds(events), want)
	}
	var started CompactionStarted
	if err := decode(compactionEvent(t, events, "context.compaction.started").Data, &started); err != nil || started.Trigger != "manual" || started.TotalChunks != 1 || started.Chunks != 1 || started.Count != 2 || started.TokensBefore != info.TokensBefore {
		t.Fatalf("started: %+v %v", started, err)
	}
	var compacted CompactionResult
	if err := decode(compactionEvent(t, events, "context.compacted").Data, &compacted); err != nil || compacted.Trigger != "manual" || compacted.TokensAfter != info.TokensAfter {
		t.Fatalf("compacted: %+v %v", compacted, err)
	}
}

func TestAutoCompactionPlanSkipIsObservable(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("甲", 1700)
	var summaries atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "unused"}, nil
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: old}, nil
		}
		return core.Reply{Text: "continued"}, nil
	})
	e := mustOpen(t, Config{Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{Budget: Budget{Calls: 2}})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.State != "Succeeded" || r.Text != "continued" || r.Compaction != nil || r.CompactionInfo != nil || summaries.Load() != 0 {
		t.Fatal(r, err, summaries.Load())
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.skipped"}) {
		t.Fatalf("compaction events = %v", got)
	}
	var stopped CompactionStopped
	if err := decode(compactionEvent(t, events, "context.compaction.skipped").Data, &stopped); err != nil || stopped != (CompactionStopped{Trigger: "auto", Stage: "plan", Reason: "not_found"}) {
		t.Fatalf("skipped: %+v %v", stopped, err)
	}
}

func TestCompactedEventCommitsWithBoundary(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("甲", 1700)
	store := newRestartStore()
	e := mustOpen(t, Config{Store: store, ContextWindow: 2048, Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			return core.Reply{Text: "handoff"}, nil
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: old}, nil
		}
		return core.Reply{Text: "continued"}, nil
	})})
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.Chat(ctx, "original"); err != nil {
		t.Fatal(err)
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.State != "Succeeded" || r.Compaction == nil {
		t.Fatal(r, err)
	}
	found := false
	for i, snapshot := range store.snapshots {
		err := snapshot.View(ctx, func(reader Reader) error {
			events, err := rows[Event](reader, "events:"+r.RunID)
			if err != nil {
				return err
			}
			has := false
			for _, event := range events {
				if event.Kind == "context.compacted" {
					has = true
				}
			}
			if !has {
				return nil
			}
			found = true
			head, err := get[historyBoundary](reader, "context_heads", s.ID)
			if err != nil {
				return fmt.Errorf("snapshot %d exposes success without a boundary: %w", i, err)
			}
			if head.Compaction.Point != *r.Compaction {
				return fmt.Errorf("snapshot %d boundary mismatch: %+v != %+v", i, head.Compaction.Point, *r.Compaction)
			}
			run, err := get[runRow](reader, "runs", r.RunID)
			if err != nil {
				return err
			}
			if run.Result.Compaction == nil || *run.Result.Compaction != *r.Compaction || run.Result.CompactionInfo == nil {
				return fmt.Errorf("snapshot %d exposes success before the run result", i)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if !found {
		t.Fatal("no persisted snapshot contained context.compacted")
	}
}
func TestAutoCompactionNoShrinkSkipIsObservable(t *testing.T) {
	ctx := integrationContext(t)
	var summaries atomic.Int32
	e := mustOpen(t, Config{
		Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			if isSummary(req) {
				summaries.Add(1)
				return core.Reply{Text: "ok"}, nil
			}
			if len(req.Messages) == 1 {
				return core.Reply{Text: "answer"}, nil
			}
			return core.Reply{Text: "continued"}, nil
		}),
		ContextWindow: 2048,
		Instructions: InstructionFunc(func(context.Context, InstructionInput) ([]prompt.Block, error) {
			return []prompt.Block{{ID: "project", Source: "test", Content: strings.Repeat("x", 7000)}}, nil
		}),
	})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.State != "Succeeded" || r.Text != "continued" || r.Compaction != nil || r.CompactionInfo != nil || summaries.Load() != 1 {
		t.Fatalf("no-shrink skip: %+v err=%v summaries=%d", r, err, summaries.Load())
	}
	events := compactionTrace(t, ctx, e, r.RunID)
	checkCompactionUsage(t, events, true)
	want := []string{"run.started", "context.compaction.started", "context.usage", "model.started", "model.completed", "context.usage", "context.compaction.skipped", "context.usage", "model.started", "model.completed", "run.finished"}
	if !slices.Equal(allEventKinds(events), want) {
		t.Fatalf("event sequence:\n got %v\nwant %v", allEventKinds(events), want)
	}
	var stopped CompactionStopped
	if err := decode(compactionEvent(t, events, "context.compaction.skipped").Data, &stopped); err != nil || stopped != (CompactionStopped{Trigger: "auto", Stage: "install", Reason: "no_shrink"}) {
		t.Fatalf("skipped: %+v %v", stopped, err)
	}
}
