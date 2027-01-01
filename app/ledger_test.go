package app

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

func TestLedgerPriceAndAdmittedSnapshot(t *testing.T) {
	ctx := integrationContext(t)
	started, release := make(chan struct{}), make(chan struct{})
	model := costTestModel{
		estimate: func(context.Context, core.Request) (core.Usage, error) {
			u := costUsage(4, 4, 0)
			u.CostMicroUSD = nil
			return u, nil
		},
		ModelFunc: func(ctx context.Context, req core.Request) (core.Reply, error) {
			close(started)
			select {
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			case <-release:
			}
			u := costUsage(3, 2, 0)
			u.CostMicroUSD = nil
			return core.Reply{Text: "answer", ModelID: "remote-42", RemoteRequestID: "provider-request", Usage: u}, nil
		},
	}
	e := mustOpen(t, Config{Model: model})
	price := PriceVersion{ModelID: "host", Revision: "v1", InputMicroUSDPerMillion: 500000, OutputMicroUSDPerMillion: 2000000}
	saved, err := e.SetPrice(ctx, price)
	if err != nil || saved.EffectiveAt.IsZero() {
		t.Fatal(saved, err)
	}
	if replay, err := e.SetPrice(ctx, price); err != nil || !replay.EffectiveAt.Equal(saved.EffectiveAt) {
		t.Fatal(replay, err)
	}
	price.OutputMicroUSDPerMillion++
	if _, err = e.SetPrice(ctx, price); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	session := mustCreate(t, e, SessionConfig{Budget: Budget{Tokens: 8, MicroUSD: 10}})
	run, err := session.Send(ctx, "question")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-started:
	}
	frame, err := read[executionFrame](ctx, e, "frames", run.TaskID)
	if err != nil || !frame.InFlight || frame.Dispatch == nil || frame.Dispatch.Hold.MicroUSD != 10 || frame.Dispatch.Hold.Tokens != 8 {
		t.Fatal(frame, err)
	}
	if len(bucketRows[UsageRecord](t, e, "usage_records")) != 0 {
		t.Fatal("premature usage record")
	}
	snap, err := e.Context().Snapshot(ctx, frame.TurnID)
	if err != nil || snap.Tokens == nil || *snap.Tokens != 4 {
		t.Fatal(snap, err)
	}
	preview, err := e.Context().Preview(ctx, run.TaskID)
	if err != nil || preview.ID != snap.ID || preview.Hash != snap.Hash {
		t.Fatal(preview, err)
	}
	price.Revision = "v2"
	price.OutputMicroUSDPerMillion = 9000000
	if _, err = e.SetPrice(ctx, price); err != nil {
		t.Fatal(err)
	}
	close(release)
	res, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || res.State != "Succeeded" || res.Usage.UnknownCount != 0 || number(res.Usage.CostMicroUSD) != 6 || res.Usage.ReleasedMicroUSD != 4 {
		t.Fatal(res, err)
	}
	receipts, err := e.UsageRecords(ctx, run.ID, Page{})
	if err != nil || len(receipts.Items) != 1 {
		t.Fatal(receipts, err)
	}
	bill := receipts.Items[0]
	if bill.DispatchID != "dispatch/"+frame.TurnID || bill.ReservationID != "reservation/"+frame.TurnID || bill.UnitPriceVersion != "v1" || bill.CostSource != "price_version" || number(bill.CostMicroUSD) != 6 || bill.Model != "remote-42" || bill.Outcome != "ok" || bill.CreatedAt.IsZero() {
		t.Fatal(bill)
	}
}

func TestLedgerRestartBeforeReceipt(t *testing.T) {
	ctx := integrationContext(t)
	store := newRestartStore()
	var calls atomic.Int32
	model := costTestModel{
		estimate: func(context.Context, core.Request) (core.Usage, error) { return costUsage(2, 3, 20), nil },
		ModelFunc: func(context.Context, core.Request) (core.Reply, error) {
			calls.Add(1)
			return core.Reply{Text: "response", Usage: costUsage(1, 1, 4)}, nil
		},
	}
	e := mustOpen(t, Config{Store: store, Model: model})
	session := mustCreate(t, e, SessionConfig{Budget: Budget{MicroUSD: 20, Tokens: 5}})
	done, err := session.Chat(ctx, "get receipt")
	if err != nil || done.State != "Succeeded" {
		t.Fatal(done, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	lost := store.first(t, func(r Reader) bool {
		frames, err := rows[executionFrame](r, "frames")
		return err == nil && len(frames) == 1 && frames[0].InFlight && frames[0].Dispatch != nil
	})
	for i := 0; i < 2; i++ {
		resumed := mustOpen(t, Config{Store: lost, Model: model})
		outcome, err := resumed.Runs().Wait(ctx, done.RunID)
		if err != nil || outcome.State != "Unknown" || outcome.Usage.Calls != 1 || outcome.Usage.UnknownCount != 1 || outcome.Usage.CostMicroUSD != nil || calls.Load() != 1 {
			t.Fatal(outcome, err, calls.Load())
		}
		bills, err := resumed.UsageRecords(ctx, done.RunID, Page{})
		if err != nil || len(bills.Items) != 1 || bills.Items[0].Outcome != "unknown" || bills.Items[0].CostMicroUSD != nil || bills.Items[0].Billable != nil {
			t.Fatal(bills, err)
		}
		run, err := read[runRow](ctx, resumed, "runs", done.RunID)
		if err != nil || run.Reserved.MicroUSD != 20 || run.Reserved.Tokens != 5 {
			t.Fatal(run.Reserved, err)
		}
		if err = resumed.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLedgerPriceRoundingAndProviderBill(t *testing.T) {
	p := PriceVersion{ModelID: "host", Revision: "flat", InputMicroUSDPerMillion: 1, OutputMicroUSDPerMillion: 1}
	if n, ok := p.charge(costUsage(1, 1, 0)); !ok || n != 1 {
		t.Fatal(n, ok)
	}
	p.InputMicroUSDPerMillion = math.MaxInt64
	if n, ok := p.charge(costUsage(1000000, 0, 0)); !ok || n != math.MaxInt64 {
		t.Fatal(n, ok)
	}
	if _, ok := p.charge(costUsage(1000001, 0, 0)); ok {
		t.Fatal("price overflow")
	}
	ctx := integrationContext(t)
	e := mustOpen(t, Config{Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Usage: costUsage(9, 7, 13)}, errors.New("provider error")
	})})
	if _, err := e.SetPrice(ctx, p); err != nil {
		t.Fatal(err)
	}
	result, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, "charged failure")
	if err != nil || result.State != "Failed" || number(result.Usage.CostMicroUSD) != 13 {
		t.Fatal(result, err)
	}
	bills, err := e.UsageRecords(ctx, result.RunID, Page{})
	if err != nil || len(bills.Items) != 1 {
		t.Fatal(bills, err)
	}
	b := bills.Items[0]
	if b.CostSource != "provider" || b.Billable == nil || !*b.Billable || b.Outcome != "failed" || b.UnitPriceVersion != "" {
		t.Fatal(b)
	}
}

func TestLedgerPriorityTrimsOptionalOnly(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{
		Model: costTestModel{
			estimate: func(_ context.Context, req core.Request) (core.Usage, error) {
				return costUsage(int64(len(req.Instructions)), 0, 0), nil
			},
			ModelFunc: func(_ context.Context, req core.Request) (core.Reply, error) {
				low := slices.ContainsFunc(req.Instructions, func(block prompt.Block) bool { return block.ID == "low" })
				high := slices.ContainsFunc(req.Instructions, func(block prompt.Block) bool { return block.ID == "high" })
				if low || !high || len(req.Instructions) != 3 || req.Messages[0].Text != "goal" {
					return core.Reply{}, core.ErrInvalid
				}
				return core.Reply{Text: "complete", Usage: costUsage(3, 0, 0)}, nil
			},
		},
		Instructions: InstructionFunc(func(context.Context, InstructionInput) ([]prompt.Block, error) {
			return []prompt.Block{{ID: "low", Content: "optional", Priority: 1}, {ID: "high", Content: "preferred", Priority: 10}}, nil
		}),
	})
	result, err := mustCreate(t, e, SessionConfig{Budget: Budget{Tokens: 3}}).Chat(ctx, "goal")
	if err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	snaps := bucketRows[ContextReport](t, e, "context_snapshots")
	if len(snaps) != 1 {
		t.Fatal(snaps)
	}
	snap, err := e.Context().Snapshot(ctx, snaps[0].TurnID)
	if err != nil || !slices.ContainsFunc(snap.Sections, func(s prompt.SectionInfo) bool { return s.ID == "low" && s.Status == "skipped" && s.Reason == "budget" }) {
		t.Fatal(snap, err)
	}
}

func TestLedgerDynamicDeadline(t *testing.T) {
	ctx := integrationContext(t)
	entered := make(chan struct{})
	e := mustOpen(t, Config{Model: core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		close(entered)
		<-ctx.Done()
		return core.Reply{}, ctx.Err()
	})})
	run, err := mustCreate(t, e, SessionConfig{}).Send(ctx, "blocked")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = e.Usage().SetBudget(ctx, run.ID, Budget{Seconds: 1}, Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Failed" {
		t.Fatal(result, err)
	}
	if bills, err := e.UsageRecords(ctx, run.ID, Page{}); err != nil || len(bills.Items) != 1 || bills.Items[0].Outcome != "timeout" {
		t.Fatal(bills, err)
	}
	origin := now().Add(-time.Minute)
	tsk := taskRow{Started: origin, Budget: Budget{Seconds: 2}}
	if deadline := taskDeadline(runRow{Started: now(), Limits: Budget{Seconds: 10}}, tsk); !deadline.Equal(origin.Add(2 * time.Second)) {
		t.Fatal(deadline)
	}
}
