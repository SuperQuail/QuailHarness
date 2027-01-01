package app

import (
	"context"
	"errors"
	"slices"

	"github.com/superquail/quailharness/core"
)

// compactionTrigger is the stable auto/manual label used in event data and
// results. A SummaryOnly run is always an explicit Context.Compact request.
func compactionTrigger(t taskRow) string {
	if t.SummaryOnly {
		return "manual"
	}
	return "auto"
}

// compactionFailureReason maps an error to a small stable category. Error text
// must never be copied into events: provider errors can contain transcript
// fragments or credentials.
func compactionFailureReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, core.ErrNotFound):
		return "not_found"
	case errors.Is(err, core.ErrInvalid):
		return "invalid"
	case errors.Is(err, core.ErrLimit):
		return "limit"
	case errors.Is(err, core.ErrBudgetExceeded):
		return "budget"
	case errors.Is(err, core.ErrConflict):
		return "conflict"
	}
	return "model"
}

func compactionStoppedData(t taskRow, stage, reason string) CompactionStopped {
	return CompactionStopped{Trigger: compactionTrigger(t), Stage: stage, Reason: reason}
}

// startedCompactionData snapshots the durable plan fields for
// context.compaction.started. The caller must hold a non-nil Summary.
func startedCompactionData(t taskRow, f *executionFrame) CompactionStarted {
	return CompactionStarted{
		Trigger:      compactionTrigger(t),
		Count:        f.Summary.Mark.Count,
		Through:      f.Summary.Mark.Through,
		Chunks:       len(f.Summary.Chunks),
		TotalChunks:  f.SummaryChunks,
		TokensBefore: f.SummaryBefore,
	}
}

// addCompactionUsage accumulates only summary model calls. sumUsage does not
// copy Calls because run totals count reservations separately.
func addCompactionUsage(dst *core.Usage, u core.Usage) {
	sumUsage(dst, u)
	dst.Calls += u.Calls
}

// saveCompactionSkipped stores the frame's skip markers and the skipped event
// in the same transaction. Observers never see an attempt end without a reason.
func (e *Engine) saveCompactionSkipped(ctx context.Context, t taskRow, f *executionFrame, stage, reason string) error {
	return e.saveCompactionStopped(ctx, t, f, "context.compaction.skipped", stage, reason)
}

// saveCompactionStopped stores the frame's stop markers and the matching event
// in the same transaction. Only the stable trigger/stage/reason leave the
// engine; error text never does.
func (e *Engine) saveCompactionStopped(ctx context.Context, t taskRow, f *executionFrame, kind, stage, reason string) error {
	return e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return err
		}
		if err := put(tx, "frames", t.ID, f); err != nil {
			return err
		}
		if err = endContextCompaction(tx, &r, t.ID, false); err != nil {
			return err
		}
		return emit(tx, &r, Event{Kind: kind, TaskID: t.ID, Data: raw(compactionStoppedData(t, stage, reason))})
	})
}

// skipInstallSummary finishes an automatic install-stage failure as a durable
// skip. f must still describe the state from before the failed install: the
// original transcript, HistoryLen and any archive reference stay untouched.
// The attempt counts toward the automatic budget and rearms from the full
// next request once it is measured.
func (e *Engine) skipInstallSummary(ctx context.Context, t taskRow, f *executionFrame, kind, reason string) error {
	f.Summary = nil
	f.SummarySkipped = true
	f.ContextAnchor = nil
	f.AutoCompactionCount++
	f.CompactionRearmPending = true
	return e.saveCompactionStopped(ctx, t, f, kind, "install", reason)
}

// The task owns the session until completion. Its live user input, inbox,
// approvals and tool continuations are never part of the committed prefix.
func (e *Engine) planSummary(ctx context.Context, t taskRow, r runRow, f *executionFrame, window int, budget core.ContextBudget) error {
	row, err := read[sessionRow](ctx, e, "sessions", t.SessionID)
	if err != nil {
		return err
	}
	if row.Busy != t.RunID {
		return core.ErrConflict
	}
	messages, err := e.history(ctx, row)
	if err != nil {
		return err
	}
	h := core.History{Messages: messages}
	prev, err := read[historyBoundary](ctx, e, "context_heads", row.ID)
	if err == nil {
		h.Compactions = []core.Compaction{prev.Compaction}
	} else if !errors.Is(err, core.ErrNotFound) {
		return err
	}
	plan, err := h.PlanCompactionForBudget(uid(), window, budget)
	if err != nil {
		return err
	}
	plan.Mark.Point.SessionID = row.ID
	if !t.SummaryOnly && (plan.Done() || !summaryAllowed(t, r, len(plan.Chunks))) {
		return core.ErrNotFound
	}
	before, err := e.archiveView(ctx, h, t.ModelID, t.Tools, t.Loaded)
	if err != nil {
		return err
	}
	f.Summary = &plan
	f.SummaryStarted = false
	f.SummaryBefore = core.EstimateContextTokens(core.Request{Messages: before})
	f.SummaryChunks = len(plan.Chunks)
	f.SummaryUsage = core.Usage{}
	return nil
}

// buildSummaryArchive is the archive builder used by installSummary. Tests may
// replace it to exercise a build failure without constructing a huge transcript.
var buildSummaryArchive = buildCompactionArchive

func (e *Engine) installSummary(ctx context.Context, t taskRow, f *executionFrame) error {
	mark := f.Summary.Mark
	started := startedCompactionData(t, f)
	wasStarted := f.SummaryStarted
	usage := f.SummaryUsage
	row, err := read[sessionRow](ctx, e, "sessions", t.SessionID)
	if err != nil {
		return err
	}
	messages, err := e.history(ctx, row)
	if err != nil {
		return err
	}
	// Reserve the archive identity before estimating the view so the archive
	// footer is part of both the no-shrink decision and TokensAfter. Nothing is
	// published unless the boundary is installed in the transaction below.
	archiveID := uid()
	mark.ArchiveRef = archiveID + "@v1"
	h := core.History{Messages: messages, Compactions: []core.Compaction{mark}}
	view, err := e.archiveView(ctx, h, t.ModelID, t.Tools, t.Loaded)
	if err != nil {
		return err
	}
	if mark.Count != len(messages) || f.HistoryLen > len(f.Messages) {
		return core.ErrConflict
	}
	after := core.EstimateContextTokens(core.Request{Messages: view})
	if !t.SummaryOnly && after >= core.EstimateContextTokens(core.Request{Messages: f.Messages[:f.HistoryLen]}) {
		// A larger handoff must not displace the original context.
		return e.skipInstallSummary(ctx, t, f, "context.compaction.skipped", "no_shrink")
	}
	// Archive exactly the raw prefix this handoff replaces. Building and
	// publishing are all-or-nothing: the frame is not mutated before this
	// transaction commits. An automatic failure becomes an install-stage skip
	// below; a manual SummaryOnly attempt returns the archive error unchanged.
	archive, err := buildSummaryArchive(archiveID, messages[:mark.Through])
	if err != nil {
		if t.SummaryOnly {
			return err
		}
		return e.skipInstallSummary(ctx, t, f, "context.compaction.failed", "archive")
	}
	// Mutate a copy and only add it to f after the transaction commits. A
	// rolled back install must not leave a half-applied frame in memory.
	next := *f
	if !t.SummaryOnly {
		if row.InternalHistory {
			view, err = e.withFailureHistory(ctx, row.ID, view)
			if err != nil {
				return err
			}
		}
		next.Messages = slices.Concat(view, f.Messages[f.HistoryLen:])
		next.HistoryLen = len(view)
	}
	next.Summary = nil
	next.Compacted = true
	next.ContextAnchor = nil
	if !t.SummaryOnly {
		next.AutoCompactionCount++
		next.CompactionRearmPending = true
	}
	next.SummarySkipped = false
	markPrefixCompaction(&next)
	result := CompactionResult{
		Point:        mark.Point,
		ArchiveRef:   mark.ArchiveRef,
		Trigger:      compactionTrigger(t),
		Count:        mark.Count,
		Through:      mark.Through,
		TokensBefore: started.TokensBefore,
		TokensAfter:  after,
		Usage:        usage,
	}
	err = e.update(ctx, func(tx Transaction) error {
		current, er := get[sessionRow](tx, "sessions", t.SessionID)
		if er != nil {
			return er
		}
		if current.Busy != t.RunID {
			return core.ErrConflict
		}
		r, er := get[runRow](tx, "runs", t.RunID)
		if er != nil {
			return er
		}
		if r.State == "CancelRequested" {
			return context.Canceled
		}
		if er = archive.write(tx, t); er != nil {
			return er
		}
		if t.SummaryOnly {
			current.Version++
		}
		// The previous request's measurement no longer describes this context.
		// Clear it with the boundary so a restart cannot resurrect it.
		current.ContextAnchor = nil
		if er = put(tx, "sessions", t.SessionID, current); er != nil {
			return er
		}
		if t.SummaryOnly {
			r.State = "Committing"
		}
		previous, er := get[historyBoundary](tx, "context_heads", t.SessionID)
		if er != nil && !errors.Is(er, core.ErrNotFound) {
			return er
		}
		head := historyBoundary{Compaction: mark, Previous: previous.Point.CheckpointID}
		if er = saveBoundary(tx, head); er != nil {
			return er
		}
		r.Result.Compaction = &mark.Point
		r.Result.CompactionInfo = &result
		if !wasStarted {
			next.SummaryStarted = true
		}
		if er = put(tx, "frames", t.ID, &next); er != nil {
			return er
		}
		if !wasStarted {
			if er = emit(tx, &r, Event{Kind: "context.compaction.started", TaskID: t.ID, Data: raw(started)}); er != nil {
				return er
			}
		}
		if er = endContextCompaction(tx, &r, t.ID, true); er != nil {
			return er
		}
		return emit(tx, &r, Event{Kind: "context.compacted", TaskID: t.ID, Data: raw(result)})
	})
	if err != nil {
		// The archive writes are staged in the same transaction as the boundary,
		// so an archive failure has already been rolled back in full. Only that
		// failure turns into a skip: other store failures and every manual
		// SummaryOnly attempt stay strict.
		if !t.SummaryOnly && errors.Is(err, errCompactionArchiveWrite) &&
			!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			return e.skipInstallSummary(ctx, t, f, "context.compaction.failed", "archive")
		}
		return err
	}
	*f = next
	return nil
}

func summaryAllowed(t taskRow, r runRow, calls int) bool {
	// Automatic compaction must leave at least one call for the actual answer.
	return (r.Limits.Calls == 0 || int64(calls) < r.Limits.Calls-r.Result.Usage.Calls) &&
		(t.Budget.Calls == 0 || int64(calls) < t.Budget.Calls-t.Consumed.Calls)
}
