package app

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/core"
)

func TestEntUniqueEventRollsBackAcrossBuckets(t *testing.T) {
	ctx := t.Context()
	st := openTestSQLite(t, t.TempDir())
	const key = "00000000000000000001"
	const bucket = "events:r"
	first := eventRecord{Event: Event{ID: "one", RunID: "r", Kind: "start", Seq: 1, TurnID: "turn", Data: json.RawMessage(`{"large":9007199254740993}`)}, AuditOutcome: "accepted"}
	if err := st.Update(ctx, func(tx Transaction) error { return put(tx, bucket, key, first) }); err != nil {
		t.Fatal(err)
	}
	err := st.Update(ctx, func(tx Transaction) error {
		if err := tx.Put("requests", "k", []byte("r")); err != nil {
			return err
		}
		if err := put(tx, "runs", "r", runRow{Run: Run{ID: "r", Cursor: 2}}); err != nil {
			return err
		}
		other := first
		other.ID = "two"
		return put(tx, bucket, key, other)
	})
	if !ent.IsConstraintError(err) {
		t.Fatalf("expected run/sequence conflict, got %v", err)
	}
	if err := st.View(ctx, func(r Reader) error {
		for b, k := range map[string]string{"requests": "k", "runs": "r"} {
			if _, err := r.Get(b, k); !errors.Is(err, core.ErrNotFound) {
				t.Errorf("partial commit %s: %v", b, err)
			}
		}
		got, err := get[eventRecord](r, bucket, key)
		if err != nil || got.ID != first.ID || got.TurnID != first.TurnID || got.AuditOutcome != first.AuditOutcome || string(got.Data) != string(first.Data) || !got.Persistent {
			t.Fatal(got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEntUpdatesKeepNullsAndMessageVersions(t *testing.T) {
	ctx := t.Context()
	st := openTestSQLite(t, t.TempDir())
	zero, no := int64(0), false
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	u := UsageRecord{ID: "u", RunID: "r", TaskID: "t", DispatchID: "d", Billable: &no, CostMicroUSD: &zero, InputTokens: &zero, CreatedAt: created}
	msgs := []core.Message{{ID: "a", Role: "user", Text: "first", Seq: 1}, {ID: "b", Role: "assistant", Text: "second", Seq: 2}}
	if err := st.Update(ctx, func(tx Transaction) error {
		if err := tx.Put("usage_records", u.ID, raw(u)); err != nil {
			return err
		}
		if err := tx.Put("messages", "s", raw(msgs)); err != nil {
			return err
		}
		got, err := get[UsageRecord](tx, "usage_records", u.ID)
		if err != nil || got.Billable == nil || *got.Billable || got.CostMicroUSD == nil || *got.CostMicroUSD != 0 {
			t.Fatal(got, err)
		}
		u.Billable, u.CostMicroUSD = nil, nil
		u.CreatedAt = created.Add(time.Hour)
		if err := put(tx, "usage_records", u.ID, u); err != nil {
			return err
		}
		msgs[1].Text = "edited"
		msgs[1].ForkPoint.MessageVersion = 2
		return put(tx, "messages", "s", msgs)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.View(ctx, func(r Reader) error {
		data, err := r.Get("usage_records", u.ID)
		if err != nil {
			return err
		}
		var got UsageRecord
		if err := json.Unmarshal(data, &got); err != nil {
			return err
		}
		if !got.CreatedAt.Equal(created) || got.DispatchID != "d" || got.Billable != nil || got.CostMicroUSD != nil || got.InputTokens == nil || *got.InputTokens != 0 {
			t.Errorf("receipt: %+v", got)
		}
		for i, msg := range msgs {
			row, err := r.(sqlReader).tx.Client.Message.Get(ctx, messageKey("s", msg))
			if err != nil {
				return err
			}
			if row.Version != int64(i+1) || row.Revision != int64(i+1) {
				t.Errorf("unexpected version: %v", row)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
