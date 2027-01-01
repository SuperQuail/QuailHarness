package app

import (
	"context"
	"errors"

	"github.com/superquail/quailharness/core"
)

// Full local input estimates on both sides of a successful installation.
// Persist until the first ordinary dispatch, including across a restart.
type turnCompactionReport struct {
	Batches      int        `json:"batches"`
	TokensBefore int        `json:"tokensBefore"`
	TokensAfter  int        `json:"tokensAfter"`
	Usage        core.Usage `json:"usage"`
}

// Both plans use the same model dispatch and settlement path. Only Summary
// can publish a history boundary, build an archive or emit history events.
func (f *executionFrame) summaryPlan() *core.CompactionPlan {
	if f.TurnSummary != nil {
		return &f.TurnSummary.Summary
	}
	return f.Summary
}

func (f *executionFrame) skipAutomaticSummary() {
	f.Summary, f.TurnSummary = nil, nil
	f.SummarySkipped = true
	f.AutoCompactionCount++
	f.CompactionRearmPending = true
}

// Rearm from a conversation measurement, never from a summary chunk.
// A failed attempt cannot keep retrying the same over-limit input.
func (e *Engine) maybeCompact(ctx context.Context, t taskRow, r runRow, f *executionFrame, full core.Request, window int, b core.ContextBudget, fitErr error) (bool, error) {
	if f.CompactionRearmPending {
		f.CompactionRearmAt = b.CompactionRearmAt(window)
		f.CompactionRearmPending = false
	}
	if f.OverflowRetry {
		return false, nil
	}
	forced := f.OverflowForced
	if !forced {
		// A hard token budget may require a smaller history even below the
		// window target. Other admission failures cannot trigger a summary.
		triggered := fitErr == nil && b.NeedsCompaction() ||
			errors.Is(fitErr, core.ErrBudgetExceeded) && (r.Limits.Tokens > 0 || t.Budget.Tokens > 0)
		if !triggered || !b.CompactionArmed(f.AutoCompactionCount, f.CompactionRearmAt, f.SummarySkipped) || !summaryAllowed(t, r, 1) {
			return false, nil
		}
	}
	err := e.planAutomaticSummary(ctx, t, r, f, full, window, b, forced)
	if err == nil {
		return true, nil
	}
	if forced {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errUnknown) {
			return false, err
		}
		return false, e.abandonOverflow(ctx, t.ID, f, err)
	}
	if errors.Is(err, core.ErrDenied) || f.HistoryLen == 0 && errors.Is(err, core.ErrNotFound) {
		// No removable batch yet. Keep the fitted request and its hard check.
		return false, nil
	}
	if !errors.Is(err, core.ErrNotFound) && !errors.Is(err, core.ErrLimit) {
		return false, err
	}
	f.SummarySkipped = true
	f.AutoCompactionCount++
	f.CompactionRearmAt = b.CompactionRearmAt(window)
	return false, e.saveCompactionSkipped(ctx, t, f, "plan", compactionFailureReason(err))
}

// Only settled frames reach this point. The planner sees the complete
// pre-trim request, including inbox entries which remain owned by the task.
func (e *Engine) planAutomaticSummary(ctx context.Context, t taskRow, r runRow, f *executionFrame, full core.Request, window int, budget core.ContextBudget, forced bool) error {
	if f.Pending != nil || f.InFlight || t.SummaryOnly {
		return core.ErrDenied
	}
	plan, err := core.PlanTurnCompaction(full, f.HistoryLen, window, budget, forced)
	if errors.Is(err, core.ErrNotFound) && f.Protocol == nil && f.HistoryLen > 0 && t.InstanceID == "" {
		return e.planSummary(ctx, t, r, f, window, budget)
	}
	if err != nil {
		return err
	}
	if plan.Summary.Done() || !summaryAllowed(t, r, len(plan.Summary.Chunks)) {
		return core.ErrNotFound
	}
	f.TurnSummary = &plan
	f.SummaryBefore = core.EstimateContextTokens(full)
	f.SummaryChunks = len(plan.Summary.Chunks)
	f.SummaryUsage = core.Usage{}
	return nil
}

// A completed cursor is already durable with the last usage receipt. The
// installation and any emergency retry are committed in one frame write.
// Do not consume a concurrent inbox update or touch the session prefix.
func (e *Engine) installTurnSummary(ctx context.Context, t taskRow, f *executionFrame) error {
	next := *f
	plan := f.TurnSummary
	messages, err := plan.Install(f.Messages, f.Protocol)
	if err != nil || plan.InputIndex != f.HistoryLen {
		next.skipAutomaticSummary()
		if f.OverflowForced {
			return e.abandonOverflow(ctx, t.ID, &next, err)
		}
	} else {
		next.Messages = messages
		next.TurnReport = &turnCompactionReport{Batches: plan.Batches, TokensBefore: f.SummaryBefore, Usage: f.SummaryUsage}
		next.TurnHandoff = nil
		if t.InstanceID == "" && f.Protocol == nil && !turnHasExternalRead(f.Messages[f.HistoryLen:]) {
			next.TurnHandoff = &turnHandoff{Text: plan.Summary.Mark.Summary}
		}
		next.TurnSummary = nil
		next.TurnCompactions++
		next.ContextAnchor = nil
		next.AutoCompactionCount++
		next.CompactionRearmPending = true
		next.SummarySkipped = false
		next.OverflowRetry = f.OverflowForced
		markPrefixCompaction(&next)
	}
	if err := e.saveTurnSummaryOutcome(ctx, t, &next); err != nil {
		return err
	}
	*f = next
	return nil
}

// A later chunk can be rejected even after the first one was admitted.
// Remove the busy flag in the same transaction as the final frame change.
func (e *Engine) saveTurnSummaryOutcome(ctx context.Context, t taskRow, f *executionFrame) error {
	return e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return err
		}
		if err = put(tx, "frames", t.ID, f); err != nil {
			return err
		}
		return endContextCompaction(tx, &r, t.ID, !f.SummarySkipped)
	})
}
