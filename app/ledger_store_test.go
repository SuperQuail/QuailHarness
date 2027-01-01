package app

import (
	"context"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestLedgerSQLiteRoundTrip(t *testing.T) {
	ctx := integrationContext(t)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		u := costUsage(2, 2, 0)
		u.CostMicroUSD = nil
		return core.Reply{Text: "counted", Usage: u}, nil
	})}
	e := mustOpen(t, cfg)
	p := PriceVersion{ModelID: "host", Revision: "local", InputMicroUSDPerMillion: 500000, OutputMicroUSDPerMillion: 2000000}
	if _, err := e.SetPrice(ctx, p); err != nil {
		t.Fatal(err)
	}
	session := mustCreate(t, e, SessionConfig{})
	result, err := session.Chat(ctx, "sum")
	if err != nil || result.State != "Succeeded" || number(result.Usage.CostMicroUSD) != 5 {
		t.Fatal(result, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	saved, err := e.UsageRecords(ctx, result.RunID, Page{})
	if err != nil || len(saved.Items) != 1 || saved.Items[0].UnitPriceVersion != "local" || number(saved.Items[0].CostMicroUSD) != 5 {
		t.Fatal(saved, err)
	}
	if _, err := e.Sessions().Delete(ctx, session.ID, Expect(session.Version)); err != nil {
		t.Fatal(err)
	}
	checkLedgerRemoved(t, e, 1)
}

func checkLedgerRemoved(t *testing.T, e *Engine, wantPrices int) {
	t.Helper()
	for _, bucket := range []string{"usage_records", "grants", "attempts", "leases", "jobs", "tool_calls", "approvals"} {
		if err := e.store.View(t.Context(), func(r Reader) error {
			m, err := r.List(bucket)
			if err != nil {
				return err
			}
			if len(m) != 0 {
				t.Fatalf("%s has stale records %v", bucket, m)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(bucketRows[PriceVersion](t, e, "prices")); got != wantPrices {
		t.Fatalf("prices=%d, want %d", got, wantPrices)
	}
}

func TestLedgerPurgeMemoryStore(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	session := mustCreate(t, e, SessionConfig{})
	result, err := session.Chat(ctx, "memory")
	if err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	run, err := e.Runs().Status(ctx, result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.update(ctx, func(tx Transaction) error {
		if err := put(tx, "tool_calls", "call", callRow{TaskID: run.TaskID, RunID: run.ID}); err != nil {
			return err
		}
		if err := put(tx, "approvals", "ap", approvalRow{Approval: Approval{ID: "ap", TaskID: run.TaskID}}); err != nil {
			return err
		}
		if err := put(tx, "grants", "g", grantRow{ID: "g", ApprovalID: "ap", TaskID: run.TaskID}); err != nil {
			return err
		}
		return put(tx, "jobs", "j", jobRow{ID: "j", CallID: "call"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Sessions().Delete(ctx, session.ID, Expect(session.Version)); err != nil {
		t.Fatal(err)
	}
	checkLedgerRemoved(t, e, 1)
}
