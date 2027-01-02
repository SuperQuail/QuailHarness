package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func contextReadings(t *testing.T, events []Event, taskID string) []ContextUsage {
	t.Helper()
	var readings []ContextUsage
	for _, ev := range events {
		if ev.Kind != "context.usage" || ev.TaskID != taskID {
			continue
		}
		var u ContextUsage
		if !ev.Persistent || json.Unmarshal(ev.Data, &u) != nil || u.TurnID != ev.TurnID || u.Version != int64(len(readings)+1) {
			t.Fatalf("invalid context update at %d: %+v", ev.Seq, u)
		}
		readings = append(readings, u)
	}
	return readings
}

func liveReading(t *testing.T, ctx context.Context, s *Session, run Run) ContextUsage {
	t.Helper()
	snap, err := s.RunSnapshot(ctx)
	if err != nil || snap.ID != run.ID || snap.TaskID != run.TaskID || snap.ContextUsage == nil {
		t.Fatalf("missing root reading during %s (seq=%d): %v", snap.State, snap.Cursor, err)
	}
	if u := contextReadings(t, compactionTrace(t, ctx, s.e, run.ID), run.TaskID); len(u) == 0 || u[len(u)-1] != *snap.ContextUsage {
		t.Fatalf("snapshot and latest durable reading disagree: %+v, %v", snap.ContextUsage, u)
	}
	return *snap.ContextUsage
}

func checkCompactionUsage(t *testing.T, events []Event, continues bool) {
	t.Helper()
	started := compactionEvent(t, events, "context.compaction.started")
	u := contextReadings(t, events, started.TaskID)
	if len(u) < 2 || !u[0].Compacting || u[1].Compacting || u[0].RequestID != "" || u[1].RequestID != "" ||
		u[0].UsedTokens != 0 || u[1].UsedTokens != 0 || u[0].Window <= 0 || !continues && len(u) != 2 {
		t.Fatal("summary call replaced the conversation or left compaction active", u)
	}
	if continues && (len(u) < 3 || u[2].Compacting || u[2].RequestID == "" || u[2].UsedTokens == 0 || u[2].Source == ContextMeasured) {
		t.Fatal("ordinary request was not remeasured after compaction", u)
	}
}

func TestLiveContextUsageToolAndChild(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	entered, release := make(chan struct{}), make(chan struct{})
	reg := appStepRegistry(t, func(ctx context.Context, n int) (json.RawMessage, error) {
		if n == 3 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return raw(fmt.Sprintf("result-%d", n)), nil
	})
	model := dispatchBudgetModel{window: 128000, output: 32000, costTestModel: costTestModel{ModelFunc: calls.generate}}
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: model, Tools: reg, Toolset: toolset.Only("agent_spawn")})
	s := mustCreate(t, e, SessionConfig{Scope: "local"})
	r, err := s.Send(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	var anchor *core.ContextAnchor
	var last ContextUsage
	for i, input := range []int64{10000, 15000, 22000} {
		call := calls.next(t, ctx, false)
		u := liveReading(t, ctx, s, r)
		estimate := core.EstimateContextTokens(call.req)
		if u.TurnID == "" || u.TurnID == last.TurnID || u.RequestID != "request/"+u.TurnID || u.Version != int64(2*i+1) ||
			u.ModelID != "host" || u.Window != 128000 || u.Reserve != 32000 || u.Soft != 96000 || u.Hard != 96000 || u.Compacting ||
			u.UsedTokens != anchor.Tokens(estimate) || i == 0 && u.Source != ContextEstimate || i > 0 && u.Source != ContextCalibrated ||
			appStepToolCount(call.req) != i || i > 0 && !strings.Contains(call.req.Messages[len(call.req.Messages)-1].Text, fmt.Sprintf("result-%d", i)) {
			t.Fatalf("dispatch %d, estimate=%d: %+v", i+1, estimate, u)
		}
		last = u
		anchor = &core.ContextAnchor{Estimate: estimate, Actual: int(input)}
		call.answer <- core.Reply{Usage: costUsage(input, 25, 0), Calls: []core.ProposedCall{
			callForTest(fmt.Sprintf("call-%d", i), "tick", fmt.Sprintf(`{"n":%d}`, i+1)),
		}}
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	measured := liveReading(t, ctx, s, r)
	if measured.UsedTokens != 22000 || measured.Version != 6 || measured.Source != ContextMeasured || measured.RequestID != last.RequestID {
		t.Fatal("waiting for tool", measured)
	}
	ledger := func() int64 {
		page, err := e.UsageRecords(ctx, r.ID, Page{})
		if err != nil || page.Next != "" {
			t.Fatal(err)
		}
		var total int64
		for _, rec := range page.Items {
			if rec.TaskID == r.TaskID {
				total += number(rec.InputTokens)
			}
		}
		return total
	}
	if got := ledger(); got != 47000 {
		t.Fatal("main input ledger", got)
	}
	child, err := e.Agents().Spawn(ctx, r.TaskID, SpawnOptions{Task: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true).answer <- core.Reply{Text: "child", Usage: costUsage(8000, 5, 0)}
	if _, err := e.Agents().WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	detail, err := s.AgentDetail(ctx, r.ID, child.TaskID)
	if err != nil || detail.ContextUsage == nil || detail.ContextUsage.UsedTokens != 8000 || detail.ContextUsage.Source != ContextMeasured ||
		liveReading(t, ctx, s, r) != measured || ledger() != 47000 {
		t.Fatal("child changed parent reading", detail.ContextUsage, err)
	}
	t.Logf("waiting for tool: %d/%d = %.1f%%, main ledger=%d, child=%d", measured.UsedTokens, measured.Window, 100*float64(measured.UsedTokens)/float64(measured.Window), ledger(), detail.ContextUsage.UsedTokens)
	status, err := e.Runs().Status(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Runs().Cancel(ctx, r.ID, "stop", Expect(status.Version)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Cancelled" || number(result.Usage.InputTokens) != 55000 {
		t.Fatal(result, err)
	}
	if snap, err := s.RunSnapshot(ctx); err != nil || snap.Session.ContextTokens != 0 || snap.ContextUsage.Compacting {
		t.Fatal("cancelled run installed an anchor", snap, err)
	}
}

func TestLiveContextUsageReceipts(t *testing.T) {
	cache, write, minus, maxCount := int64(300), int64(700), int64(-1), int64(math.MaxInt64)
	for _, tc := range []struct {
		name string
		u    core.Usage
		want int
	}{
		{"cache", core.Usage{InputTokens: &cache, CacheReadTokens: &cache, CacheWriteTokens: &write, OutputTokens: &write}, 1300},
		{"missing", core.Usage{CacheReadTokens: &cache}, 0},
		{"negative", core.Usage{InputTokens: &cache, CacheWriteTokens: &minus}, 0},
		{"overflow", core.Usage{InputTokens: &maxCount, CacheWriteTokens: &cache}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate)})
			s := mustCreate(t, e, SessionConfig{})
			r, err := s.Send(ctx, "check")
			if err != nil {
				t.Fatal(err)
			}
			call := calls.next(t, ctx, false)
			before := liveReading(t, ctx, s, r)
			call.answer <- core.Reply{Text: "done", Usage: tc.u}
			result, err := e.Runs().Wait(ctx, r.ID)
			if err != nil || tc.name == "negative" && (result.State != "Failed" || result.Reason != core.ErrBudgetExceeded.Error()) ||
				tc.name != "negative" && result.State != "Succeeded" {
				t.Fatal(result, err)
			}
			after := liveReading(t, ctx, s, r)
			row, err := read[sessionRow](ctx, e, "sessions", s.ID)
			if err != nil || tc.want == 0 && (after != before || row.ContextAnchor != nil) || tc.want > 0 &&
				(after.UsedTokens != tc.want || after.Source != ContextMeasured || after.RequestID != before.RequestID || row.ContextAnchor == nil || row.ContextAnchor.Actual != tc.want) {
				t.Fatal(before, after, row.ContextAnchor, err)
			}
		})
	}
}

func TestLiveContextUsageMissingReceiptDoesNotAnchor(t *testing.T) {
	for _, source := range []ContextUsageSource{ContextCalibrated, ContextUpperBound} {
		t.Run(string(source), func(t *testing.T) {
			ctx := integrationContext(t)
			calls := make(agentTestModel)
			model := costTestModel{ModelFunc: calls.generate, estimate: func(context.Context, core.Request) (core.Usage, error) {
				return costUsage(3000, 100, 1), nil
			}}
			cfg := SessionConfig{}
			if source == ContextUpperBound {
				cfg.Budget.Tokens = 20000
			}
			e := mustOpen(t, Config{Model: model, ContextWindow: 128000})
			s := mustCreate(t, e, cfg)
			for i, input := range []string{"seed", "continue"} {
				r, err := s.Send(ctx, input)
				if err != nil {
					t.Fatal(err)
				}
				call := calls.next(t, ctx, false)
				before := liveReading(t, ctx, s, r)
				reply := core.Reply{Text: "done"}
				if i == 0 {
					reply.Usage = costUsage(1100, 10, 1)
				}
				call.answer <- reply
				if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Succeeded" {
					t.Fatal(result, err)
				}
				row, err := read[sessionRow](ctx, e, "sessions", s.ID)
				if err != nil || i == 0 && (row.ContextAnchor == nil || row.ContextAnchor.Actual != 1100) {
					t.Fatal("missing seed measurement", row.ContextAnchor, err)
				}
				if i == 1 && (before.Source != source || before.UsedTokens <= 0 || liveReading(t, ctx, s, r) != before || row.ContextAnchor != nil) {
					t.Fatal("unmeasured reading reused as an anchor", before, row.ContextAnchor)
				}
			}
		})
	}
}

func TestLiveContextUsageCancelSummary(t *testing.T) {
	for _, manual := range []bool{false, true} {
		name := "during ordinary turn"
		if manual {
			name = "manual compaction"
		}
		t.Run(name, func(t *testing.T) {
			ctx := integrationContext(t)
			started := make(chan struct{})
			m := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
				if isSummary(req) {
					close(started)
					<-ctx.Done()
					return core.Reply{Usage: costUsage(789, 3, 0)}, ctx.Err()
				}
				return core.Reply{Text: strings.Repeat("旧", 1500), Usage: costUsage(1900, 2, 0)}, nil
			})
			e := mustOpen(t, Config{Model: m, ContextWindow: 2048})
			s := mustCreate(t, e, SessionConfig{})
			if first, err := s.Chat(ctx, "seed"); err != nil || first.State != "Succeeded" {
				t.Fatal(first.State, err)
			}
			var r Run
			var err error
			wantTokens := 0
			if manual {
				r, err = s.send(ctx, nil, true, []Option{Expect(s.Version)})
				wantTokens = 1900
			} else {
				r, err = s.Send(ctx, "continue")
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if u := liveReading(t, ctx, s, r); !u.Compacting || u.RequestID != "" || u.Window != 2048 {
				t.Fatal("summary should not take over input", u)
			}
			if _, err := e.Runs().Cancel(ctx, r.ID, "stop", Expect(r.Version)); err != nil {
				t.Fatal(err)
			}
			if res, err := e.Runs().Wait(ctx, r.ID); err != nil || res.State != "Cancelled" {
				t.Fatal(res.State, err)
			}
			snap, err := s.RunSnapshot(ctx)
			if err != nil || snap.ContextUsage == nil || snap.ContextUsage.Compacting || snap.ContextUsage.UsedTokens != 0 || snap.Session.ContextTokens != wantTokens {
				t.Fatal("wrong anchor after stopping compaction", snap.ContextUsage, snap.Session.ContextTokens, wantTokens, err)
			}
			checkCompactionUsage(t, compactionTrace(t, ctx, e, r.ID), false)
			turns, err := e.modelUncommittedTurns(ctx, s.ID)
			if err != nil || manual && len(turns) != 0 || !manual && (len(turns) != 1 || turns[0].input.Text != "continue") {
				t.Fatal("unexpected context change", turns, err)
			}
		})
	}
}

func TestLiveContextUsageSwitch(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	makeModel := func(window int) core.LanguageModel {
		return dispatchBudgetModel{window: window, output: 8000, costTestModel: costTestModel{ModelFunc: calls.generate}}
	}
	var effects atomic.Int32
	e := mustOpen(t, Config{ModelID: "A", Model: makeModel(128000), Models: ModelMap{"B": makeModel(32000)}, Tools: runModelTools(t, &effects)})
	s := mustCreate(t, e, SessionConfig{Scope: "local"})
	r, err := s.Send(ctx, "switch")
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, false)
	for _, id := range []string{"B", "A"} {
		if _, err := s.SetRunModel(ctx, RunModelOptions{RunID: r.ID, ModelID: id, Tools: true}, Expect(s.Version)); err != nil {
			t.Fatal(err)
		}
		u := liveReading(t, ctx, s, r)
		if u.RequestID != "" || u.ModelID != id || u.UsedTokens != 0 || id == "B" && (u.Window != 32000 || u.Soft != 24000) {
			t.Fatal("old reading survived switch", u)
		}
	}
	late := runModelProposal()
	late.Usage = costUsage(11999, 5, 0)
	first.answer <- late
	next := calls.next(t, ctx, false)
	if u := liveReading(t, ctx, s, r); u.Source != ContextEstimate || u.UsedTokens != core.EstimateContextTokens(next.req) {
		t.Fatal("late receipt calibrated new request", u)
	}
	next.answer <- core.Reply{Text: "done", Usage: costUsage(100, 5, 0)}
	result, err := e.Runs().Wait(ctx, r.ID)
	if err != nil || result.State != "Succeeded" || number(result.Usage.InputTokens) != 12099 || effects.Load() != 1 {
		t.Fatal(result, effects.Load(), err)
	}
	for _, u := range contextReadings(t, compactionTrace(t, ctx, e, r.ID), r.TaskID) {
		if u.UsedTokens == 11999 {
			t.Fatal("late receipt escaped", u)
		}
	}
}

func TestLiveContextUsageSkipLaterChunk(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{})
	r := runRow{Run: Run{ID: "r", TaskID: "main", State: "Running", Version: 1}}
	task := taskRow{Task: Task{ID: r.TaskID, RunID: r.ID}, ModelID: "m"}
	u := ContextUsage{RequestID: "request/1", TurnID: "1", ModelID: "m", UsedTokens: 1200, Source: ContextMeasured}
	if err := e.update(ctx, func(tx Transaction) error {
		if err := beginContextUsage(tx, &r, task.ID, u, false); err != nil {
			return err
		}
		for range 2 {
			if err := beginContextUsage(tx, &r, task.ID, ContextUsage{}, true); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var f executionFrame
	f.skipAutomaticSummary()
	if err := e.saveTurnSummaryOutcome(ctx, task, &f); err != nil {
		t.Fatal(err)
	}
	rows := contextReadings(t, compactionTrace(t, ctx, e, r.ID), task.ID)
	u.Version = 3
	if len(rows) != 3 || !rows[1].Compacting || rows[2] != u {
		t.Fatal("skipped chunk left previous input busy", rows)
	}
}

func TestLiveContextUsageLateRetryReceipt(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{})
	r := runRow{Run: Run{ID: "r", TaskID: "main", State: "Running", Version: 1}}
	task := taskRow{Task: Task{ID: r.TaskID, RunID: r.ID}, ModelID: "m"}
	old := ContextUsage{RequestID: "request/1", TurnID: "1", ModelID: "m", UsedTokens: 20, Source: ContextEstimate}
	next := old
	next.RequestID, next.TurnID, next.UsedTokens = "request/2", "2", 30
	err := e.update(ctx, func(tx Transaction) error {
		for _, u := range []ContextUsage{old, next} {
			if err := beginContextUsage(tx, &r, task.ID, u, false); err != nil {
				return err
			}
		}
		wrongTurn, wrongRequest := next, next
		wrongTurn.TurnID = old.TurnID
		wrongRequest.RequestID = old.RequestID
		for _, sent := range []ContextUsage{old, wrongTurn, wrongRequest, next, old, next} {
			cursor := r.Cursor
			anchor, err := measureContextUsage(tx, &r, task, sent, costUsage(100+cursor, 2, 0), sent.UsedTokens)
			if err != nil {
				return err
			}
			accept := sent == next && cursor == 2
			if (anchor != nil) != accept || (cursor != r.Cursor) != accept {
				return fmt.Errorf("unexpected receipt at %d for %s", cursor, sent.RequestID)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	u := contextReadings(t, compactionTrace(t, ctx, e, r.ID), task.ID)
	if len(u) != 3 || u[2].RequestID != next.RequestID || u[2].UsedTokens != 102 || u[2].Source != ContextMeasured {
		t.Fatal("stale or duplicate receipt was applied", u)
	}
}

func TestLiveContextUsageRetryAndAppend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := integrationContext(t)
		var calls atomic.Int32
		var fitted int
		e := mustOpen(t, Config{Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			if calls.Add(1) == 1 {
				return core.Reply{Usage: costUsage(777, 1, 0)}, errors.New("model provider returned an error: overloaded")
			}
			if len(req.Messages) != 2 || req.Messages[1].Text != "correction" {
				return core.Reply{}, core.ErrInvalid
			}
			fitted = core.EstimateContextTokens(req)
			return core.Reply{Text: "ok", Usage: costUsage(901, 1, 0)}, nil
		})})
		s := mustCreate(t, e, SessionConfig{})
		r, err := s.Send(ctx, "retry")
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		// Inspect the first settlement before the retry clock advances.
		first := liveReading(t, ctx, s, r)
		frame, err := read[executionFrame](ctx, e, "frames", r.TaskID)
		if err != nil || frame.ModelRetry == nil || frame.TurnID != first.TurnID || frame.ContextAnchor != nil || first.Source != ContextEstimate {
			t.Fatal("failed attempt created an anchor or lost its reading", first, frame.ContextAnchor, err)
		}
		if _, err = e.Runs().Append(ctx, r.ID, "correction", Expect(r.Version)); err != nil {
			t.Fatal(err)
		}
		if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Succeeded" || calls.Load() != 2 {
			t.Fatal(result, err)
		}
		events := compactionTrace(t, ctx, e, r.ID)
		u := contextReadings(t, events, r.TaskID)
		if len(u) != 3 || u[0] != first || u[1].Source != ContextEstimate || u[0].RequestID == u[1].RequestID ||
			u[0].TurnID == u[1].TurnID || u[1].UsedTokens != fitted || u[2].RequestID != u[1].RequestID ||
			u[2].TurnID != u[1].TurnID || u[2].Source != ContextMeasured || u[2].UsedTokens != 901 {
			t.Fatal("retry or append used stale input", u)
		}
		bills, err := e.UsageRecords(ctx, r.ID, Page{})
		if err != nil || bills.Next != "" || len(bills.Items) != 2 {
			t.Fatal("missing attempt receipts", bills, err)
		}
		byID := make(map[string]UsageRecord)
		for _, bill := range bills.Items {
			byID[bill.RequestID] = bill
		}
		for i, reading := range u[:2] {
			turn := reading.TurnID
			snap, err := e.Context().Snapshot(ctx, turn)
			bill := byID[reading.RequestID]
			if err != nil || turn == "" || snap.TurnID != turn || snap.ModelID != reading.ModelID || reading.RequestID != "request/"+turn ||
				bill.TaskID != r.TaskID || bill.ID != "usage/"+turn || bill.DispatchID != "dispatch/"+turn ||
				bill.Outcome != []string{"failed", "ok"}[i] || number(bill.InputTokens) != []int64{777, 901}[i] {
				t.Fatal("request, snapshot and ledger disagree", i, reading, bill, err)
			}
			var kinds []string
			for _, ev := range events {
				if ev.TaskID == r.TaskID && ev.TurnID == turn {
					switch ev.Kind {
					case "context.usage", "model.started", "model.completed", "model.retrying":
						kinds = append(kinds, ev.Kind)
					}
				}
			}
			want := []string{"context.usage model.started model.completed model.retrying", "context.usage model.started context.usage model.completed"}
			if strings.Join(kinds, " ") != want[i] {
				t.Fatal("unexpected retry event order", i, kinds)
			}
		}
		row, err := read[sessionRow](ctx, e, "sessions", s.ID)
		if err != nil || row.ContextAnchor == nil || row.ContextAnchor.Key != u[2].ModelID || row.ContextAnchor.Estimate != fitted || row.ContextAnchor.Actual != 901 {
			t.Fatal("retry committed the wrong anchor", row.ContextAnchor, err)
		}
		t.Logf("2 distinct turns and requests, ledger failed=777 ok=901, anchor=%d", row.ContextAnchor.Actual)
	})
}
