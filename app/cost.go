package app

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/superquail/quailharness/core"
)

// Unknown fields count unbounded calls, including in-flight calls that
// started before SetBudget. PendingCost counts unbilled calls whose upper
// bounds are still included in MicroUSD.
type usageHold struct {
	MicroUSD, Tokens                        int64
	UnknownCost, UnknownTokens, PendingCost int
}

// Subtract instead of adding potentially large provider-supplied numbers.
func fits(limit int64, amounts ...int64) bool {
	for _, v := range amounts {
		if v < 0 || v > limit {
			return false
		}
		limit -= v
	}
	return true
}

func estimateTurn(ctx context.Context, m core.LanguageModel, req core.Request, run, task Budget) (usageHold, error) {
	return estimateWithPrice(ctx, m, req, run, task, PriceVersion{}, nil)
}

func estimateWithPrice(ctx context.Context, m core.LanguageModel, req core.Request, run, task Budget, p PriceVersion, report *ContextReport) (usageHold, error) {
	if err := ctx.Err(); err != nil {
		return usageHold{}, err
	}
	cost := run.MicroUSD > 0 || task.MicroUSD > 0
	tokens := run.Tokens > 0 || task.Tokens > 0
	var u core.Usage
	if cost || tokens {
		est, ok := m.(core.UsageEstimator)
		if !ok {
			return usageHold{}, fmt.Errorf("%w: model has no usage estimator", core.ErrBudgetExceeded)
		}
		var err error
		u, err = est.EstimateUsage(ctx, core.CloneRequest(req))
		if ctx.Err() != nil {
			return usageHold{}, ctx.Err()
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return usageHold{}, err
			}
			return usageHold{}, fmt.Errorf("%w: cannot bound model usage: %w", core.ErrBudgetExceeded, err)
		}
	}
	if u.CostMicroUSD == nil {
		if amount, ok := p.charge(u); ok {
			u.CostMicroUSD = &amount
			u.UnknownCount = 0
		}
	}
	read, write := number(u.CacheReadTokens), number(u.CacheWriteTokens)
	if u.InputTokens != nil && fits(math.MaxInt, *u.InputTokens, read, write) && report != nil {
		count := int(*u.InputTokens + read + write)
		report.Tokens = &count
	}
	h := usageHold{}
	if u.CostMicroUSD == nil || u.UnknownCount != 0 || *u.CostMicroUSD < 0 {
		if cost {
			return usageHold{}, fmt.Errorf("%w: missing cost upper bound", core.ErrBudgetExceeded)
		}
		h.UnknownCost = 1
	} else {
		h.MicroUSD = *u.CostMicroUSD
	}
	if u.InputTokens == nil || u.OutputTokens == nil || !fits(math.MaxInt64, *u.InputTokens, *u.OutputTokens, read, write) {
		if tokens {
			return usageHold{}, fmt.Errorf("%w: missing token upper bound", core.ErrBudgetExceeded)
		}
		h.UnknownTokens = 1
	} else {
		h.Tokens = *u.InputTokens + *u.OutputTokens + read + write
	}
	return h, nil
}

func exceedsReserved(u core.Usage, h usageHold, b Budget) bool {
	return b.Calls > 0 && u.Calls > b.Calls ||
		b.Tokens > 0 && (h.UnknownTokens > 0 || !fits(b.Tokens, number(u.InputTokens), number(u.OutputTokens), number(u.CacheReadTokens), number(u.CacheWriteTokens), h.Tokens)) ||
		b.MicroUSD > 0 && (h.UnknownCost > 0 || u.UnknownCount > h.PendingCost || !fits(b.MicroUSD, number(u.CostMicroUSD), h.MicroUSD))
}

// reserveTurn and settleTurn use rows freshly read in the caller's transaction.
// Both task and shared limits must pass before either ledger changes.
func reserveTurn(r *runRow, t *taskRow, h usageHold) error {
	reserve := func(u core.Usage, current usageHold, b Budget) (usageHold, bool) {
		if u.Calls == math.MaxInt64 || !fits(math.MaxInt64, current.MicroUSD, h.MicroUSD) || !fits(math.MaxInt64, current.Tokens, h.Tokens) {
			return usageHold{}, false
		}
		u.Calls++
		current.MicroUSD += h.MicroUSD
		current.Tokens += h.Tokens
		current.UnknownCost += h.UnknownCost
		current.UnknownTokens += h.UnknownTokens
		return current, !exceedsReserved(u, current, b)
	}
	shared, ok := reserve(r.Result.Usage, r.Reserved, r.Limits)
	if !ok {
		return core.ErrBudgetExceeded
	}
	local, ok := reserve(t.Consumed, t.Reserved, t.Budget)
	if !ok {
		return core.ErrBudgetExceeded
	}
	r.Reserved, t.Reserved = shared, local
	r.Result.Usage.Calls++
	t.Consumed.Calls++
	return nil
}

func settleTurn(r *runRow, t *taskRow, h usageHold, actual core.Usage) bool {
	// Invalid values cannot refund earlier charges. Missing amounts keep their
	// bound occupied until a bill exists. Known dimensions settle independently.
	invalid := false
	for _, amount := range []**int64{&actual.InputTokens, &actual.OutputTokens, &actual.CacheReadTokens, &actual.CacheWriteTokens, &actual.CostMicroUSD} {
		if *amount != nil && **amount < 0 {
			*amount = nil
			invalid = true
		}
	}
	if actual.ElapsedMillis < 0 || actual.UnknownCount < 0 {
		invalid = true
		actual.ElapsedMillis = 0
		actual.UnknownCount = 1
	}
	if actual.CostMicroUSD == nil || actual.UnknownCount > 0 {
		actual.UnknownCount = 1
	}
	settle := func(u *core.Usage, current *usageHold, b Budget) bool {
		if current.MicroUSD < h.MicroUSD || current.Tokens < h.Tokens || current.UnknownCost < h.UnknownCost || current.UnknownTokens < h.UnknownTokens {
			return true
		}
		if actual.UnknownCount == 0 {
			current.UnknownCost -= h.UnknownCost
			current.MicroUSD -= h.MicroUSD
			freed := max(0, h.MicroUSD-number(actual.CostMicroUSD))
			u.ReleasedMicroUSD += min(math.MaxInt64-u.ReleasedMicroUSD, freed)
		} else if h.UnknownCost == 0 {
			current.MicroUSD -= min(h.MicroUSD, number(actual.CostMicroUSD))
			current.PendingCost++
		}
		if actual.InputTokens != nil && actual.OutputTokens != nil {
			current.UnknownTokens -= h.UnknownTokens
			current.Tokens -= h.Tokens
		} else {
			remaining := h.Tokens
			for _, n := range []*int64{actual.InputTokens, actual.OutputTokens, actual.CacheReadTokens, actual.CacheWriteTokens} {
				remaining -= min(remaining, number(n))
			}
			current.Tokens -= h.Tokens - remaining
		}
		sumUsage(u, actual)
		// Never let a malformed aggregate wrap around into available credit.
		for _, amount := range []**int64{&u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.CostMicroUSD} {
			if *amount != nil && **amount < 0 {
				**amount = math.MaxInt64
				invalid = true
			}
		}
		if u.ElapsedMillis < 0 {
			u.ElapsedMillis = math.MaxInt64
			invalid = true
		}
		return exceedsReserved(*u, *current, b)
	}
	shared := settle(&r.Result.Usage, &r.Reserved, r.Limits)
	local := settle(&t.Consumed, &t.Reserved, t.Budget)
	return invalid || shared || local
}
