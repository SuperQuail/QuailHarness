package app

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

// PriceVersion is an immutable USD schedule. Prices are integer microdollars
// per one million tokens. A zero EffectiveAt takes effect on the first save.
type PriceVersion struct {
	ModelID, Revision                                         string
	InputMicroUSDPerMillion, OutputMicroUSDPerMillion         int64
	CacheReadMicroUSDPerMillion, CacheWriteMicroUSDPerMillion *int64
	EffectiveAt                                               time.Time
}

func (p PriceVersion) key() string { return digest(raw([]string{p.ModelID, p.Revision})) }

func writePrice(tx Transaction, p PriceVersion) (PriceVersion, error) {
	previous, err := get[PriceVersion](tx, "prices", p.key())
	if err == nil {
		if p.EffectiveAt.IsZero() {
			p.EffectiveAt = previous.EffectiveAt
		}
		p.EffectiveAt = p.EffectiveAt.UTC()
		if !reflect.DeepEqual(previous, p) {
			return PriceVersion{}, core.ErrConflict
		}
		return previous, nil
	}
	if !errors.Is(err, core.ErrNotFound) {
		return PriceVersion{}, err
	}
	if p.EffectiveAt.IsZero() {
		p.EffectiveAt = now()
	}
	p.EffectiveAt = p.EffectiveAt.UTC()
	return p, put(tx, "prices", p.key(), p)
}

// SetPrice publishes a version without changing any request already admitted.
func (e *Engine) SetPrice(ctx context.Context, p PriceVersion) (PriceVersion, error) {
	if strings.TrimSpace(p.ModelID) == "" || strings.TrimSpace(p.Revision) == "" || p.InputMicroUSDPerMillion < 0 || p.OutputMicroUSDPerMillion < 0 || number(p.CacheReadMicroUSDPerMillion) < 0 || number(p.CacheWriteMicroUSDPerMillion) < 0 {
		return PriceVersion{}, core.ErrInvalid
	}
	if e.ctx.Err() != nil {
		return PriceVersion{}, context.Canceled
	}
	if _, err := e.resolveModel(ctx, p.ModelID); err != nil {
		return PriceVersion{}, err
	}
	var saved PriceVersion
	err := e.update(ctx, func(tx Transaction) error {
		var err error
		saved, err = writePrice(tx, p)
		return err
	})
	if err != nil {
		return PriceVersion{}, err
	}
	return saved, nil
}

func currentPrice(r Reader, id string, at time.Time) (PriceVersion, error) {
	all, err := rows[PriceVersion](r, "prices")
	if err != nil {
		return PriceVersion{}, err
	}
	var best PriceVersion
	for _, p := range all {
		if p.ModelID != id || p.EffectiveAt.After(at) {
			continue
		}
		if best.Revision == "" || p.EffectiveAt.After(best.EffectiveAt) || (p.EffectiveAt.Equal(best.EffectiveAt) && p.Revision > best.Revision) {
			best = p
		}
	}
	return best, nil
}

func (e *Engine) priceAt(ctx context.Context, id string) (p PriceVersion, err error) {
	err = e.store.View(ctx, func(r Reader) error {
		var er error
		p, er = currentPrice(r, id, now())
		return er
	})
	return
}

// Price a complete token pair with one rounding operation. Intermediate
// multiplication may exceed int64 even when the final charge fits.
func (p PriceVersion) charge(u core.Usage) (int64, bool) {
	if p.Revision == "" || u.InputTokens == nil || u.OutputTokens == nil || *u.InputTokens < 0 || *u.OutputTokens < 0 {
		return 0, false
	}
	amount := new(big.Int).Mul(big.NewInt(*u.InputTokens), big.NewInt(p.InputMicroUSDPerMillion))
	amount.Add(amount, new(big.Int).Mul(big.NewInt(*u.OutputTokens), big.NewInt(p.OutputMicroUSDPerMillion)))
	for _, cache := range []struct{ count, rate *int64 }{
		{u.CacheReadTokens, p.CacheReadMicroUSDPerMillion},
		{u.CacheWriteTokens, p.CacheWriteMicroUSDPerMillion},
	} {
		n := number(cache.count)
		if n < 0 || n > 0 && cache.rate == nil {
			return 0, false
		}
		amount.Add(amount, new(big.Int).Mul(big.NewInt(n), big.NewInt(number(cache.rate))))
	}
	amount.Add(amount, big.NewInt(999999))
	amount.Quo(amount, big.NewInt(1000000))
	if !amount.IsInt64() {
		return 0, false
	}
	return amount.Int64(), true
}

// UsageRecord represents one physical model dispatch. A nil cost or billable
// flag means no definitive value was supplied or could be computed.
type UsageRecord struct {
	ID                string    `json:"id"`
	RunID             string    `json:"run_id"`
	TaskID            string    `json:"task_id"`
	RequestID         string    `json:"request_id"`
	DispatchID        string    `json:"dispatch_id"`
	ReservationID     string    `json:"reservation_id"`
	Provider          string    `json:"provider"`
	Model             string    `json:"model"`
	ModelVersion      string    `json:"model_version"`
	InputTokens       *int64    `json:"input_tokens"`
	OutputTokens      *int64    `json:"output_tokens"`
	CacheReadTokens   *int64    `json:"cache_read_tokens"`
	CacheWriteTokens  *int64    `json:"cache_write_tokens"`
	UnitPriceVersion  string    `json:"unit_price_version"`
	CostMicroUSD      *int64    `json:"cost_usd"`
	CostSource        string    `json:"cost_source"`
	Outcome           string    `json:"outcome"`
	Billable          *bool     `json:"billable"`
	ModelSwitchReason string    `json:"model_switch_reason"`
	CreatedAt         time.Time `json:"created_at"`
}

// UsageRecords lists a run's receipts including its child agents.
func (e *Engine) UsageRecords(ctx context.Context, runID string, p Page) (PageOf[UsageRecord], error) {
	var items []UsageRecord
	err := e.store.View(ctx, func(r Reader) error {
		if _, err := get[runRow](r, "runs", runID); err != nil {
			return err
		}
		all, err := rows[UsageRecord](r, "usage_records")
		if err != nil {
			return err
		}
		for _, rec := range all {
			if rec.RunID == runID {
				items = append(items, rec)
			}
		}
		return nil
	})
	if err != nil {
		return PageOf[UsageRecord]{}, err
	}
	slices.SortFunc(items, func(a, b UsageRecord) int {
		if v := a.CreatedAt.Compare(b.CreatedAt); v != 0 {
			return v
		}
		return strings.Compare(a.ID, b.ID)
	})
	return pageOf(items, p)
}

type modelDispatch struct {
	Hold                                      usageHold
	Price                                     PriceVersion
	Provider, RemoteID, Version, SwitchReason string
	SentAt                                    time.Time
}

func beginDispatch(tx Transaction, t taskRow, r runRow, f *executionFrame, hold usageHold, p PriceVersion, client core.LanguageModel) error {
	at := now()
	admitted, err := currentPrice(tx, t.ModelID, at)
	if err != nil {
		return err
	}
	// A revision may have become effective while the estimator was running.
	if admitted.Revision != p.Revision {
		return errChanged
	}
	d := &modelDispatch{
		Hold: hold, Price: p, SentAt: at, SwitchReason: r.ModelSwitchReason,
		Provider: "@host", RemoteID: t.ModelID,
	}
	if info, err := get[core.ModelInfo](tx, "models", t.ModelID); err == nil {
		if info.RemoteID != "" {
			d.RemoteID = info.RemoteID
		}
		d.Version = info.Version
		if prov, err := get[Provider](tx, "providers", info.ProviderID); err == nil && prov.Name != "" {
			d.Provider = prov.Name
		} else if info.ProviderID != "" {
			d.Provider = info.ProviderID
		}
	} else if !errors.Is(err, core.ErrNotFound) {
		return err
	}
	if m, ok := client.(*core.Model); ok {
		d.RemoteID = m.RemoteID()
		if m.Protocol() == "mock" && p.Revision == "" {
			d.Price, err = writePrice(tx, PriceVersion{ModelID: t.ModelID, Revision: "mock-zero-v1", EffectiveAt: time.Unix(1, 0).UTC()})
			if err != nil {
				return err
			}
		}
	}
	f.Dispatch = d
	return nil
}

// Bill separately from RunResult totals so an unbilled dispatch cannot
// inherit the last call's price or quantities.
func (d *modelDispatch) priceUsage(u *core.Usage) (source, revision string) {
	if u.CostMicroUSD != nil && *u.CostMicroUSD >= 0 && u.UnknownCount == 0 {
		return "provider", ""
	}
	if u.CostMicroUSD == nil {
		if amount, ok := d.Price.charge(*u); ok {
			u.CostMicroUSD = &amount
			u.UnknownCount = 0
			return "price_version", d.Price.Revision
		}
	}
	return "unknown", ""
}

func cleanCount(n *int64) *int64 {
	if n == nil || *n < 0 {
		return nil
	}
	v := *n
	return &v
}

func settleDispatch(tx Transaction, t *taskRow, r *runRow, f *executionFrame, reply *core.Reply, failure error) (bool, error) {
	d := f.Dispatch
	if d == nil {
		return false, fmt.Errorf("%w: missing dispatch", core.ErrConflict)
	}
	ended := now()
	outcome := "ok"
	switch {
	case errors.Is(failure, errUnknown):
		outcome = "unknown"
	case errors.Is(failure, context.Canceled):
		outcome = "cancelled"
	case errors.Is(failure, context.DeadlineExceeded):
		outcome = "timeout"
	case failure != nil:
		outcome = "failed"
	}
	u := &reply.Usage
	source, revision := d.priceUsage(u)
	if u.ElapsedMillis == 0 {
		u.ElapsedMillis = max(0, ended.Sub(d.SentAt).Milliseconds())
	}
	if u.CostMicroUSD == nil {
		u.UnknownCount = 1
	}
	u.Calls = 1
	over := settleTurn(r, t, d.Hold, *u)
	if t.Allocation.TokenLimit > 0 || t.Allocation.CostLimit > 0 {
		if err := checkPools(tx, *r, t, false); errors.Is(err, core.ErrBudgetExceeded) {
			over = true
		} else if err != nil {
			return false, err
		}
	}
	var billable *bool
	if source != "unknown" {
		b := number(u.CostMicroUSD) > 0
		billable = &b
	}
	remote := d.RemoteID
	if reply.ModelID != "" {
		remote = reply.ModelID
	}
	turn := f.TurnID
	rec := UsageRecord{
		ID: "usage/" + turn, RunID: r.ID, TaskID: t.ID,
		RequestID: "request/" + turn, DispatchID: "dispatch/" + turn, ReservationID: "reservation/" + turn,
		Provider: d.Provider, Model: remote, ModelVersion: d.Version,
		InputTokens: cleanCount(u.InputTokens), OutputTokens: cleanCount(u.OutputTokens),
		CacheReadTokens: cleanCount(u.CacheReadTokens), CacheWriteTokens: cleanCount(u.CacheWriteTokens),
		UnitPriceVersion: revision, CostMicroUSD: cleanCount(u.CostMicroUSD),
		CostSource: source, Outcome: outcome, Billable: billable,
		ModelSwitchReason: d.SwitchReason, CreatedAt: ended,
	}
	if err := put(tx, "usage_records", rec.ID, rec); err != nil {
		return false, err
	}
	f.Dispatch = nil
	return over, nil
}

// Recovery runs before worker startup. Committing the receipt, updated
// aggregates and cleared marker together makes repeated opens idempotent.
func recoverDispatches(tx Transaction, skip map[string]bool, tasks []taskRow) error {
	for _, t := range tasks {
		if skip[t.RunID] || terminal(t.State) || t.Role == "" {
			continue
		}
		f, err := get[executionFrame](tx, "frames", t.ID)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if !f.InFlight || f.Dispatch == nil {
			continue
		}
		// Interrupted tool receipts may already have released an approval
		// executor on this task in the same recovery transaction.
		t, err = get[taskRow](tx, "tasks", t.ID)
		if err != nil {
			return err
		}
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return err
		}
		reply := core.Reply{}
		if _, err = settleDispatch(tx, &t, &r, &f, &reply, errUnknown); err != nil {
			return err
		}
		f.InFlight = false
		f.Failure = errUnknown.Error()
		if err = put(tx, "tasks", t.ID, t); err != nil {
			return err
		}
		if err = put(tx, "frames", t.ID, f); err != nil {
			return err
		}
		if err = emit(tx, &r, Event{Kind: "model.recovered", TaskID: t.ID, InstanceID: t.InstanceID, TurnID: f.TurnID, Data: raw(reply.Usage)}); err != nil {
			return err
		}
	}
	return nil
}
