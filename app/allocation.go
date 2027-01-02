package app

import (
	"time"

	"github.com/superquail/quailharness/core"
)

// allocation follows the parent task, including through a child which
// shares its parent's pool. Only explicit caps create another reservation.
type allocation struct {
	ID, Parent            string
	InheritedDeadline     time.Time
	TokenLimit, CostLimit int64
}

func (t taskRow) poolID() string {
	if t.Allocation.ID != "" {
		return t.Allocation.ID
	}
	return t.Allocation.Parent
}

func (t *taskRow) inheritPool(parent taskRow) {
	limits := parent.estimateLimits()
	a := allocation{
		Parent: parent.poolID(), InheritedDeadline: taskDeadline(runRow{}, parent),
		CostLimit: limits.MicroUSD, TokenLimit: limits.Tokens,
	}
	if t.Budget.Calls > 0 || t.Budget.Tokens > 0 || t.Budget.MicroUSD > 0 {
		a.ID = "delegation/" + t.ID
	}
	t.Allocation = a
}

func (t taskRow) estimateLimits() Budget {
	b := t.Budget
	if cap := t.Allocation.CostLimit; cap > 0 && (b.MicroUSD == 0 || cap < b.MicroUSD) {
		b.MicroUSD = cap
	}
	if cap := t.Allocation.TokenLimit; cap > 0 && (b.Tokens == 0 || cap < b.Tokens) {
		b.Tokens = cap
	}
	return b
}

// An active subtree consumes at least its explicit caps. Terminal children
// release only the unused part; outstanding estimates stay charged.
type allocated struct{ calls, tokens, cost int64 }

func (a *allocated) add(b allocated) error {
	const limit = 1<<63 - 1
	if !fits(limit, a.calls, b.calls) || !fits(limit, a.tokens, b.tokens) || !fits(limit, a.cost, b.cost) {
		return core.ErrBudgetExceeded
	}
	a.calls += b.calls
	a.tokens += b.tokens
	a.cost += b.cost
	return nil
}

func (a allocated) over(b Budget) bool {
	return b.Calls > 0 && a.calls > b.Calls || b.Tokens > 0 && a.tokens > b.Tokens || b.MicroUSD > 0 && a.cost > b.MicroUSD
}

// checkPools walks this run's admitted task tree in the transaction.
func checkPools(tx Reader, r runRow, candidate *taskRow, probe bool) error {
	if candidate != nil && candidate.ID == r.TaskID && len(candidate.Children) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var walk func(string, string) (allocated, error)
	walk = func(id, parent string) (allocated, error) {
		if seen[id] {
			return allocated{}, core.ErrConflict
		}
		seen[id] = true
		var t taskRow
		if candidate != nil && candidate.ID == id {
			t = *candidate
		} else {
			var err error
			t, err = get[taskRow](tx, "tasks", id)
			if err != nil {
				return allocated{}, err
			}
		}
		if t.RunID != r.ID || t.ParentID != parent {
			return allocated{}, core.ErrConflict
		}
		u, h := t.Consumed, t.Reserved
		a := allocated{u.Calls, h.Tokens, h.MicroUSD}
		if err := a.add(allocated{tokens: number(u.InputTokens), cost: number(u.CostMicroUSD)}); err != nil {
			return a, err
		}
		for _, n := range []*int64{u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens} {
			if err := a.add(allocated{tokens: number(n)}); err != nil {
				return a, err
			}
		}
		if probe && candidate != nil && id == candidate.ID {
			if err := a.add(allocated{calls: 1}); err != nil {
				return a, err
			}
		}
		for _, instance := range t.Children {
			child, err := get[childRow](tx, "instances", instance)
			if err != nil {
				return a, err
			}
			part, err := walk(child.TaskID, id)
			if err != nil {
				return a, err
			}
			if err = a.add(part); err != nil {
				return a, err
			}
		}
		if parent != "" && !terminal(t.State) {
			if a.over(t.Budget) {
				return a, core.ErrBudgetExceeded
			}
			a.calls = max(a.calls, t.Budget.Calls)
			a.cost = max(a.cost, t.Budget.MicroUSD)
			a.tokens = max(a.tokens, t.Budget.Tokens)
		}
		return a, nil
	}
	total, err := walk(r.TaskID, "")
	if err != nil {
		return err
	}
	if candidate != nil && !seen[candidate.ID] {
		return core.ErrConflict
	}
	if total.over(r.Limits) {
		return core.ErrBudgetExceeded
	}
	return nil
}
