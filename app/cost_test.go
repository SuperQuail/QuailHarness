package app

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

type costTestModel struct {
	core.ModelFunc
	estimate func(context.Context, core.Request) (core.Usage, error)
}

func (m costTestModel) EstimateUsage(ctx context.Context, req core.Request) (core.Usage, error) {
	return m.estimate(ctx, req)
}

func costUsage(input, output, cost int64) core.Usage {
	return core.Usage{InputTokens: &input, OutputTokens: &output, CostMicroUSD: &cost}
}

func TestUsageEstimatorBounds(t *testing.T) {
	ctx := t.Context()
	mock, _ := core.NewModel(core.ModelConfig{Protocol: "mock", RemoteID: "demo"})
	if h, err := estimateTurn(ctx, mock, core.Request{}, Budget{MicroUSD: 1}, Budget{}); err != nil || h.MicroUSD != 0 || h.UnknownCost != 0 {
		t.Fatal(h, err)
	}
	if _, err := estimateTurn(ctx, mock, core.Request{}, Budget{}, Budget{Tokens: 1}); !errors.Is(err, core.ErrBudgetExceeded) {
		t.Fatal(err)
	}
	var called atomic.Bool
	client := costTestModel{estimate: func(context.Context, core.Request) (core.Usage, error) {
		called.Store(true)
		return core.Usage{}, core.ErrUnsupported
	}}
	if _, err := estimateTurn(ctx, client, core.Request{}, Budget{Calls: 5}, Budget{}); err != nil || called.Load() {
		t.Fatal(err)
	}
	if _, err := estimateTurn(ctx, client, core.Request{}, Budget{}, Budget{MicroUSD: 2}); !errors.Is(err, core.ErrBudgetExceeded) || !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
	for _, u := range []core.Usage{{}, costUsage(1, -1, 0), costUsage(1, math.MaxInt64, 0), costUsage(2, 3, -1), {InputTokens: new(int64), CostMicroUSD: new(int64)}} {
		client.estimate = func(context.Context, core.Request) (core.Usage, error) { return u, nil }
		if _, err := estimateTurn(ctx, client, core.Request{}, Budget{Tokens: 5}, Budget{MicroUSD: 10}); !errors.Is(err, core.ErrBudgetExceeded) {
			t.Fatal(u, err)
		}
	}
}

func TestCostRefusesUnboundedDispatch(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		calls.Add(1)
		return core.Reply{Text: "dispatched"}, nil
	})
	e, err := New(model)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, cap := range []Budget{{MicroUSD: 1}, {Tokens: 1}} {
		session, err := e.Sessions().Create(ctx, SessionConfig{Budget: cap})
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.Chat(ctx, "no bound")
		if err != nil || result.State == "Succeeded" || result.Usage.Calls != 0 || calls.Load() != 0 {
			t.Fatal(result, err)
		}
	}
}

func TestCostReserveAndSettleRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started := make(chan struct{})
	resume := make(chan struct{})
	var e *Engine
	model := costTestModel{
		estimate: func(ctx context.Context, req core.Request) (core.Usage, error) {
			// Estimation must be outside the transaction. The estimate is not allowed
			// to change the request that the client will actually receive.
			if _, err := e.Sessions().List(ctx, "", Page{}); err != nil {
				return core.Usage{}, err
			}
			req.Messages[0].Text = "mutated"
			return costUsage(3, 7, 20), nil
		},
		ModelFunc: func(ctx context.Context, req core.Request) (core.Reply, error) {
			close(started)
			select {
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			case <-resume:
			}
			return core.Reply{Text: req.Messages[0].Text, Usage: costUsage(3, 2, 6)}, nil
		},
	}
	var err error
	e, err = New(model)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	session, err := e.Sessions().Create(ctx, SessionConfig{Budget: Budget{Tokens: 10, MicroUSD: 20, Calls: 1}})
	if err != nil {
		t.Fatal(err)
	}
	run, err := session.Send(ctx, "unchanged")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, bounds := range []Budget{{MicroUSD: 19}, {Tokens: 9}} {
		if _, err := e.Usage().SetBudget(ctx, run.ID, bounds, Expect(run.Version)); !errors.Is(err, core.ErrBudgetExceeded) {
			t.Fatal(err)
		}
	}
	close(resume)
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.Text != "unchanged" || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	u := result.Usage
	if u.Calls != 1 || u.ReleasedMicroUSD != 14 || number(u.CostMicroUSD) != 6 || number(u.InputTokens) != 3 || number(u.OutputTokens) != 2 {
		t.Fatal(u)
	}
	saved, err := read[runRow](ctx, e, "runs", run.ID)
	if err != nil || saved.Reserved != (usageHold{}) {
		t.Fatal(saved.Reserved, err)
	}
}

func TestCostConcurrentChildren(t *testing.T) {
	ctx := t.Context()
	store := NewMemoryStore()
	r := runRow{Run: Run{ID: "r"}, Limits: Budget{MicroUSD: 10, Tokens: 10}}
	if err := store.Update(ctx, func(tx Transaction) error { return put(tx, "runs", r.ID, r) }); err != nil {
		t.Fatal(err)
	}
	h := usageHold{MicroUSD: 6, Tokens: 6}
	var wg sync.WaitGroup
	var accepted, refused atomic.Int32
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := store.Update(ctx, func(tx Transaction) error {
				run, err := get[runRow](tx, "runs", "r")
				if err != nil {
					return err
				}
				task := taskRow{Task: Task{ID: string(rune('a' + i)), ParentID: "root"}}
				if err = reserveTurn(&run, &task, h); err != nil {
					return err
				}
				if err = put(tx, "tasks", task.ID, task); err != nil {
					return err
				}
				return put(tx, "runs", run.ID, run)
			})
			if err == nil {
				accepted.Add(1)
			} else if errors.Is(err, core.ErrBudgetExceeded) {
				refused.Add(1)
			} else {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 1 || refused.Load() != 11 {
		t.Fatalf("accepted %d refused %d", accepted.Load(), refused.Load())
	}
	if err := store.View(ctx, func(reader Reader) error {
		shared, err := get[runRow](reader, "runs", r.ID)
		if err != nil {
			return err
		}
		tasks, err := rows[taskRow](reader, "tasks")
		if err != nil {
			return err
		}
		if shared.Result.Usage.Calls != 1 || shared.Reserved != h || len(tasks) != 1 || tasks[0].Reserved != h {
			t.Fatal(shared, tasks)
		}
		if settleTurn(&shared, &tasks[0], h, costUsage(1, 2, 3)) {
			t.Fatal("unexpected overage")
		}
		return reserveTurn(&shared, &taskRow{}, h)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCostPartialBillsAndOverflow(t *testing.T) {
	h := usageHold{MicroUSD: 9, Tokens: 6}
	r := runRow{Limits: Budget{MicroUSD: 10, Tokens: 10}}
	task := taskRow{Budget: Budget{Tokens: 5}}
	if err := reserveTurn(&r, &task, h); !errors.Is(err, core.ErrBudgetExceeded) || r.Reserved != (usageHold{}) || r.Result.Usage.Calls != 0 {
		t.Fatal(r, err)
	}
	task.Budget.Tokens = 6
	if err := reserveTurn(&r, &task, h); err != nil {
		t.Fatal(err)
	}
	actual := costUsage(2, 2, 3)
	actual.CostMicroUSD = nil
	if settleTurn(&r, &task, h, actual) || r.Reserved.MicroUSD != 9 || r.Reserved.Tokens != 0 || r.Result.Usage.UnknownCount != 1 || r.Result.Usage.CostMicroUSD != nil {
		t.Fatal(r)
	}
	if err := reserveTurn(&r, &taskRow{}, usageHold{MicroUSD: 2}); !errors.Is(err, core.ErrBudgetExceeded) {
		t.Fatal(err)
	}
	if err := reserveTurn(&r, &taskRow{}, usageHold{MicroUSD: 1}); err != nil {
		t.Fatal(err)
	}
	if !exceedsReserved(core.Usage{}, usageHold{UnknownCost: 1}, Budget{MicroUSD: 10}) || !exceedsReserved(core.Usage{}, usageHold{UnknownTokens: 1}, Budget{Tokens: 10}) {
		t.Fatal("unestimated calls must block a new hard cap")
	}
	if !exceedsReserved(costUsage(math.MaxInt64, 1, 0), usageHold{}, Budget{Tokens: math.MaxInt64}) {
		t.Fatal("token overflow treated as credit")
	}
	r = runRow{Limits: Budget{MicroUSD: 10}}
	task = taskRow{}
	if err := reserveTurn(&r, &task, h); err != nil {
		t.Fatal(err)
	}
	if !settleTurn(&r, &task, h, costUsage(1, 2, 11)) || number(r.Result.Usage.CostMicroUSD) != 11 {
		t.Fatal(r)
	}
}
