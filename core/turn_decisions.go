package core

import (
	"context"
	"errors"
	"fmt"
)

// NeedsCompaction reports ordinary window pressure after FitContext. Trimming
// can already have reached the target, even if the original input hit Soft.
func (b ContextBudget) NeedsCompaction() bool {
	return b.Before >= b.Soft && b.Tokens > b.Target
}

// Trimming an anchored prefix can raise the new local estimate. Compare and
// rearm against the same pressure so an unchanged refit cannot trigger again.
func (b ContextBudget) compactionPressure() int { return max(b.Before, b.Tokens) }

// CompactionArmed gates automatic attempts independently of their trigger.
// Crossing Hard can rearm a successful installation, never a failed attempt.
func (b ContextBudget) CompactionArmed(attempts, rearmAt int, skipped bool) bool {
	return attempts < MaxAutomaticCompactions &&
		(attempts == 0 || b.compactionPressure() >= rearmAt || b.Tokens > b.Hard && !skipped)
}

// CompactionRearmAt uses the ordinary conversation size, never a summary chunk.
func (b ContextBudget) CompactionRearmAt(window int) int {
	return compactionRearmAt(b.compactionPressure(), window)
}

func compactionRearmAt(tokens, window int) int {
	return tokens + max(window/10, 2048)
}

func confirmedOverflow(err error) bool {
	return errors.Is(err, ErrContextOverflow) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// CanRecoverOverflow checks a failed ordinary request. A forced compaction
// may bypass pressure thresholds but cannot rewrite a protected continuation.
func (r Request) CanRecoverOverflow(err error, recoveries int) bool {
	return recoveries < MaxOverflowRecoveries && confirmedOverflow(err) && r.canTrimToolResults()
}

// OverflowFailure preserves both the provider overflow and its recovery error.
func OverflowFailure(cause error) error {
	if cause == nil {
		return ErrContextOverflow
	}
	if errors.Is(cause, ErrContextOverflow) {
		return cause
	}
	return fmt.Errorf("%w: %w", ErrContextOverflow, cause)
}

// ContinueWithPreviews fits one settled batch in declaration order. Check
// alignment before using positional file projections or host locators. The
// caller retains the original receipts for history and checkpointing.
func (reply Reply) ContinueWithPreviews(outputs []ToolOutput, window int, locate func(int) string) (Request, error) {
	if reply.continuation == nil || len(reply.continuation.calls) != len(outputs) {
		return Request{}, ErrInvalid
	}
	calls := reply.continuation.calls
	for i, call := range calls {
		if outputs[i].CallID != call.CallID {
			return Request{}, ErrInvalid
		}
	}
	preview := ProjectFileOutputs(outputs, calls, window, locate)
	if len(preview) != len(outputs) {
		return Request{}, ErrLimit
	}
	return reply.Continue(preview...)
}
