package app

import (
	"context"
	"errors"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestNestedBudgetReservation(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	model := costTestModel{ModelFunc: calls.generate, estimate: func(context.Context, core.Request) (core.Usage, error) {
		return costUsage(1, 1, 3), nil
	}}
	cfg := Config{DataDir: t.TempDir(), Model: model, Toolset: toolset.Of(toolset.Delegation), MaxDepth: 2}
	e := mustOpen(t, cfg)
	run, parent := startAgentRun(t, ctx, e, calls)
	mid, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "middle", Budget: Budget{MicroUSD: 9, Tokens: 6}})
	if err != nil {
		t.Fatal(err)
	}
	middle := calls.next(t, ctx, true)
	for _, big := range []Budget{{MicroUSD: 7}, {Tokens: 5}} {
		if _, err = e.Agents().Spawn(ctx, mid.TaskID, SpawnOptions{Task: "excess", Budget: big}); !errors.Is(err, core.ErrBudgetExceeded) {
			t.Fatal(big, err)
		}
	}
	leaf, err := e.Agents().Spawn(ctx, mid.TaskID, SpawnOptions{Task: "leaf", Budget: Budget{Calls: 1}})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true).answer <- core.Reply{Text: "verified", Usage: costUsage(1, 1, 3)}
	if _, err = e.Agents().WaitAll(ctx, []string{leaf.ID}); err != nil {
		t.Fatal(err)
	}
	middle.answer <- core.Reply{Text: "draft", Usage: costUsage(1, 1, 3)}
	calls.next(t, ctx, true).answer <- core.Reply{Text: "audit", Usage: costUsage(1, 1, 3)}
	finishAgentRun(t, ctx, e, calls, run, parent, "audit", "Succeeded")
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	if n := scalar(t, db, "SELECT count(*) FROM quail_usage_records"); n != 5 {
		t.Fatal(n)
	}
}

func TestConcurrentChildReservations(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation)}
	e := mustOpen(t, cfg)
	session := mustCreate(t, e, SessionConfig{Budget: Budget{Calls: 9}})
	run, err := session.Send(ctx, "parent request")
	if err != nil {
		t.Fatal(err)
	}
	parent := calls.next(t, ctx, false)
	type admission struct {
		child Child
		err   error
	}
	accepted := make(chan admission, 8)
	for range 8 {
		go func() {
			child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect", Budget: Budget{Calls: 2}})
			accepted <- admission{child, err}
		}()
	}
	var ids []string
	for range 8 {
		a := <-accepted
		if a.err == nil {
			ids = append(ids, a.child.ID)
		} else if !errors.Is(a.err, core.ErrBudgetExceeded) {
			t.Fatal(a.err)
		}
	}
	if len(ids) != 4 {
		t.Fatal(ids)
	}
	if _, err = e.Usage().SetBudget(ctx, run.ID, Budget{Calls: 8}, Expect(run.Version)); !errors.Is(err, core.ErrBudgetExceeded) {
		t.Fatal(err)
	}
	for range 4 {
		calls.next(t, ctx, true).answer <- core.Reply{Text: "checked"}
	}
	if _, err = e.Agents().WaitAll(ctx, ids); err != nil {
		t.Fatal(err)
	}
	// Each child used one of the two reserved calls. All four unused slots return to the pool.
	last, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "verify", Budget: Budget{Calls: 4}})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true).answer <- core.Reply{Text: "verified"}
	if _, err = e.Agents().WaitAll(ctx, []string{last.ID}); err != nil {
		t.Fatal(err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "verified", "Succeeded")
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, cfg.DataDir)
	defer db.Close()
	verifyDatabase(t, db)
	if n := scalar(t, db, "SELECT count(*) FROM quail_usage_records"); n != 7 {
		t.Fatal(n)
	}
	if n := scalar(t, db, "SELECT count(*) FROM quail_records WHERE bucket='tasks'"); n != 6 {
		t.Fatal(n)
	}
	db.Close()
	e = mustOpen(t, cfg)
	if _, err = e.Sessions().Delete(ctx, session.ID, Expect(session.Version)); err != nil {
		t.Fatal(err)
	}
}
