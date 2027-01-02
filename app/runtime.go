package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// executionFrame is the last durable boundary. A model dispatch without a
// recorded reply is never retried implicitly after restart.
type executionFrame struct {
	InstructionVersion     int64
	SummarySkipped         bool
	HistoryLen             int
	ToolWindow             int // context window of the pending proposal
	Summary                *core.CompactionPlan
	TurnSummary            *core.TurnCompactionPlan `json:",omitempty"`
	TurnCompactions        int                      `json:",omitempty"` // installed only, never a session boundary
	TurnReport             *turnCompactionReport    `json:",omitempty"`
	TurnHandoff            *turnHandoff             `json:",omitempty"`
	HandoffUsed            bool                     `json:",omitempty"`
	Prefix                 *requestPrefixState      `json:",omitempty"`
	SummaryStarted         bool                     // context.compaction.started was committed for Summary
	SummaryBefore          int                      // pre-compaction estimate of the message view
	SummaryChunks          int                      // chunks the current Summary plan started with
	SummaryUsage           core.Usage               // summary-only usage of the current plan
	Compacted              bool
	ContextAnchor          *core.ContextAnchor
	AutoCompactionCount    int
	CompactionRearmAt      int
	CompactionRearmPending bool // rearm after the next full non-summary request is measured
	OverflowRecoveries     int  // emergency compactions started for this task
	OverflowForced         bool // provider-confirmed overflow requires a forced compaction
	OverflowRetry          bool // forced compaction installed; the next dispatch is its retry
	OverflowInstalling     bool // forced install committed; SummarySkipped distinguishes no progress
	Protocol               *core.ProtocolState
	FinalReplay            *core.ChatReplay `json:",omitempty"`
	Dispatch               *modelDispatch
	ModelChange            *turnModelChange `json:",omitempty"`
	ModelRetry             *modelRetry      `json:",omitempty"`
	Messages               []core.Message
	// UserInputs keeps user-authored Inbox texts already consumed for this
	// task. Review evidence must still see them after Inbox is cleared.
	UserInputs []string
	TurnID     string
	Steps      int
	Files      core.FileVersions
	Plan       *core.ToolPlan `json:",omitempty"`
	Pending    *core.Reply
	Final      *core.Reply
	Failure    string
	InFlight   bool
	PlanDone   bool
	Delivered  map[string]bool
}

func (e *Engine) launch(id string) {
	e.mu.Lock()
	if e.ctx.Err() != nil || e.workers[id] != nil {
		e.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(e.ctx)
	e.workers[id] = cancel
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.wg.Done()
		defer func() { cancel(); e.mu.Lock(); delete(e.workers, id); e.mu.Unlock(); e.signal() }()
		defer func() {
			if v := recover(); v != nil {
				e.complete(id, core.Reply{}, fmt.Errorf("worker panic: %v", v))
			}
		}()
		reply, err := e.execute(ctx, id)
		if e.ctx.Err() == nil {
			e.complete(id, reply, err)
		}
	}()
}

func (e *Engine) stopTask(id string) {
	e.mu.Lock()
	if f := e.workers[id]; f != nil {
		f()
	}
	e.mu.Unlock()
}

func (e *Engine) stopRun(id string) {
	ts, err := list[taskRow](e.ctx, e, "tasks")
	if err != nil {
		e.failStore(err)
		return
	}
	for _, t := range ts {
		if t.RunID == id {
			e.stopTask(t.ID)
		}
	}
}

// Only the engine that owns a run can launch workers for it.
func (e *Engine) checkRunOwner(tx Reader, runID string) error {
	if e.owner == nil {
		return nil
	}
	id, err := get[string](tx, "run_owners", runID)
	if err != nil {
		return err
	}
	if id != e.owner.ID {
		return core.ErrBusy
	}
	return nil
}

func (e *Engine) recover(ctx context.Context) error {
	e.blockedSessions = make(map[string]bool)
	if err := e.recoverJobs(ctx); err != nil {
		return err
	}
	var ts []taskRow
	// A process lost between dispatch and its receipt cannot safely reissue
	// the call. Pending approvals, in contrast, have not been dispatched.
	err := e.update(ctx, func(tx Transaction) error {
		// Only reclaim runs whose previous owner has released its OS lock.
		// Claim and recovery share the same IMMEDIATE writer transaction.
		skip := map[string]bool{}
		if e.owner != nil {
			owners, err := tx.List("run_owners")
			if err != nil {
				return err
			}
			for run, data := range owners {
				var id string
				if err = decode(data, &id); err != nil {
					return err
				}
				active, err := e.owner.Alive(id)
				if err != nil {
					return err
				}
				if active {
					skip[run] = true
				}
			}
		}

		// Validate each session separately before claiming a run, settling an
		// interrupted call or launching any workers. Preserve incompatible
		// checkpoints for a build capable of reading them.
		var err error
		var calls []callRow
		ts, calls, err = e.recoveryRows(tx, skip)
		if err != nil {
			return err
		}
		for _, c := range calls {
			if skip[c.RunID] {
				continue
			}
			// An unfinished host delegation has lost its waiting caller. It
			// cannot be replayed as a model tool on a different engine.
			if c.HostSpawn && (c.Result.State == "Pending" || c.Result.State == "Running") {
				if err := cancelHostSpawn(tx, c.Result.CallID); err != nil {
					return err
				}
				continue
			}
			if c.Result.State != "Running" {
				continue
			}
			// The run owner and the engine that dispatched an approved
			// foreground command may hold different process leases.
			if c.GrantID != "" && e.owner != nil {
				task, err := get[taskRow](tx, "tasks", c.TaskID)
				if err != nil {
					return err
				}
				if owner := task.ApprovalExecutors[c.Result.CallID]; owner != "" {
					alive, err := e.owner.Alive(owner)
					if err != nil {
						return err
					}
					if alive {
						continue
					}
				}
			}
			if err = recordLostToolReceipt(tx, &c); err != nil {
				return err
			}
		}
		if err = recoverDispatches(tx, skip, ts); err != nil {
			return err
		}
		ts = slices.DeleteFunc(ts, func(t taskRow) bool { return skip[t.RunID] })
		for _, t := range ts {
			if terminal(t.State) || t.Role == "" {
				continue
			}
			// Dispatch settlement may have updated this task's usage.
			t, err = get[taskRow](tx, "tasks", t.ID)
			if err != nil {
				return err
			}
			if e.owner != nil {
				if err = put(tx, "run_owners", t.RunID, e.owner.ID); err != nil {
					return err
				}
			}
			mode, err := e.attemptMode(tx, t)
			if err != nil {
				return err
			}
			lease, err := get[ExecutionLease](tx, "leases", leaseKey(t))
			if err != nil {
				return err
			}
			mode = limitMode(mode, lease.Mode)
			if lease.Mode != mode {
				lease.Mode = mode
				if err = put(tx, "leases", lease.ID, lease); err != nil {
					return err
				}
			}
			if t.Mode != mode {
				// Freeze any reduction before restarting a worker. A later
				// reopen must not broaden this already accepted attempt.
				t.Mode = mode
				if err = put(tx, "tasks", t.ID, t); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, t := range ts {
		if terminal(t.State) || t.Role == "" {
			continue
		}
		if _, err := e.Sessions().Get(ctx, t.SessionID); err != nil {
			return err
		}
	}
	for _, t := range ts {
		if !terminal(t.State) && t.Role != "" {
			e.launch(t.ID)
		}
	}
	return nil
}

type frameDeliveredKey struct{}

// saveFrame persists frame Delivered markers and shared child Delivered flags
// in one transaction. f.Delivered is authoritative for model context delivery.
func (e *Engine) saveFrame(ctx context.Context, id string, f *executionFrame) error {
	return e.update(ctx, func(tx Transaction) error {
		if err := put(tx, "frames", id, f); err != nil {
			return err
		}
		for childID, done := range f.Delivered {
			if !done {
				continue
			}
			child, err := get[childRow](tx, "instances", childID)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if child.Delivered {
				continue
			}
			child.Delivered = true
			if err := put(tx, "instances", childID, child); err != nil {
				return err
			}
		}
		return nil
	})
}

func (e *Engine) boundary(ctx context.Context, id string) (taskRow, runRow, error) {
	t, err := read[taskRow](ctx, e, "tasks", id)
	if err != nil {
		return t, runRow{}, err
	}
	r, err := read[runRow](ctx, e, "runs", t.RunID)
	if err != nil {
		return t, r, err
	}
	if terminal(r.State) || terminal(t.State) || r.State == "CancelRequested" || t.Cancel {
		return t, r, context.Canceled
	}
	return t, r, nil
}

func (e *Engine) execute(ctx context.Context, id string) (out core.Reply, failure error) {
	t, err := read[taskRow](ctx, e, "tasks", id)
	if err != nil {
		return core.Reply{}, err
	}
	r, err := read[runRow](ctx, e, "runs", t.RunID)
	if err != nil {
		return core.Reply{}, err
	}
	ctx, stop := e.watchBudget(ctx, t, false)
	defer func() {
		if errors.Is(failure, context.Canceled) && context.Cause(ctx) != nil {
			failure = context.Cause(ctx)
		}
		stop()
	}()
	t, r, err = e.boundary(ctx, id)
	if err != nil {
		return core.Reply{}, err
	}
	if t.State == "Committing" && t.WaitReason == "failed_attempt" {
		// The prior owner had already abandoned this attempt and may
		// have stopped children. Never dispatch the abandoned turn.
		return core.Reply{}, errUnknown
	}
	if t.InstanceID != "" {
		ctx = context.WithValue(ctx, childIdentity{}, t.InstanceID)
	} else if r.ChildConversation {
		return core.Reply{}, e.waitAgentConversation(ctx, t)
	}
	f, err := read[executionFrame](ctx, e, "frames", id)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return core.Reply{}, err
	}
	if f.InFlight || f.Failure == errUnknown.Error() {
		return core.Reply{}, errUnknown
	}
	if err := f.Files.Bind(attemptKey(t), t.root(e.cfg.Root), t.Workspace, e.cfg.Runner); err != nil {
		return core.Reply{}, err
	}
	if f.Delivered == nil {
		f.Delivered = map[string]bool{}
	}
	if f.Messages == nil && !t.SummaryOnly {
		if t.InstanceID != "" {
			f.Messages, err = e.childInput(ctx, t)
			if err != nil {
				return core.Reply{}, err
			}
		} else {
			sess, err := read[sessionRow](ctx, e, "sessions", t.SessionID)
			if err != nil {
				return core.Reply{}, err
			}
			// A new main-session frame inherits the last completed anchor only
			// when it was measured for this exact model id. Summary tasks and
			// detached children never load the session anchor.
			if sess.ContextAnchor != nil && sess.ContextAnchor.Key == t.ModelID {
				anchor := *sess.ContextAnchor
				f.ContextAnchor = &anchor
			}
			xs, err := e.contextHistory(ctx, sess)
			if err != nil {
				return core.Reply{}, err
			}
			if !sess.InternalHistory {
				// Hosts can return a window starting well after seq 1, or
				// messages with no sequence numbers. Never reuse a position.
				base := int64(len(xs))
				for _, m := range xs {
					base = max(base, m.Seq)
				}
				if base > sess.Seq {
					err = e.update(ctx, func(tx Transaction) error {
						x, er := get[sessionRow](tx, "sessions", sess.ID)
						if er != nil {
							return er
						}
						if x.Busy != r.ID {
							return core.ErrConflict
						}
						x.Seq = max(x.Seq, base)
						return put(tx, "sessions", x.ID, x)
					})
					if err != nil {
						return core.Reply{}, err
					}
				}
			}
			f.HistoryLen = len(xs)
			f.Messages = core.Assemble(xs, r.Input)
		}
	}
	if t.InstanceID == "" && !f.PlanDone && len(r.Plans) > 0 && t.InstructionVersion == 0 {
		if err := e.dispatchPlans(ctx, t, r, &f); err != nil {
			return core.Reply{}, err
		}
		f.PlanDone = true
		if err = e.saveFrame(ctx, id, &f); err != nil {
			return core.Reply{}, err
		}
	}
	for {
		t, r, err = e.boundary(ctx, id)
		if err != nil {
			return core.Reply{}, err
		}
		if t.InstanceID != "" {
			c, er := read[childRow](ctx, e, "instances", t.InstanceID)
			if er != nil {
				return core.Reply{}, er
			}
			if c.Report != nil {
				return core.Reply{Text: c.Report.Conclusion}, nil
			}
		}
		if f.Failure != "" {
			return core.Reply{}, errors.New(f.Failure)
		}
		if retry := f.ModelRetry; retry != nil {
			if t.ModelID != retry.ModelID || t.ReasoningEffort != retry.ReasoningEffort || t.InstructionVersion != f.InstructionVersion || len(t.Inbox) != 0 {
				f.ModelRetry = nil // A new request gets its own retry count.
			} else if delay := time.Until(retry.At); delay > 0 {
				select {
				case <-ctx.Done():
					return core.Reply{}, ctx.Err()
				case <-e.watch():
				case <-time.After(delay):
				}
				continue // Recheck task controls and run normal admission.
			}
		}
		if f.OverflowInstalling && f.summaryPlan() == nil {
			// installSummary committed before a restart. A no-shrink skip is not
			// progress; an installed compaction earns the one emergency retry.
			if f.SummarySkipped {
				return core.Reply{}, e.abandonOverflow(ctx, id, &f, nil)
			}
			f.OverflowInstalling, f.OverflowRetry = false, true
			if err = e.saveFrame(ctx, id, &f); err != nil {
				return core.Reply{}, err
			}
			continue
		}
		if f.TurnSummary != nil && f.TurnSummary.Summary.Done() {
			if err = e.installTurnSummary(ctx, t, &f); err != nil {
				return core.Reply{}, err
			}
			continue
		}
		if f.Summary != nil && f.Summary.Done() {
			forced := f.OverflowForced && !f.OverflowRetry
			if forced {
				f.OverflowInstalling = true
			}
			if err = e.installSummary(ctx, t, &f); err != nil {
				if forced && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, errUnknown) {
					return core.Reply{}, e.abandonOverflow(ctx, id, &f, err)
				}
				return core.Reply{}, err
			}
			if forced {
				if f.SummarySkipped {
					return core.Reply{}, e.abandonOverflow(ctx, id, &f, nil)
				}
				f.OverflowInstalling, f.OverflowRetry = false, true
				if err = e.saveFrame(ctx, id, &f); err != nil {
					return core.Reply{}, err
				}
			}
			continue
		}
		if t.SummaryOnly && f.Compacted {
			return core.Reply{}, nil
		}
		if f.Final != nil {
			more := false
			if len(t.Children) > 0 && len(t.Inbox) == 0 {
				more, err = e.collect(ctx, t, &f)
				if err != nil {
					return core.Reply{}, err
				}
			}
			if !more && len(t.Inbox) == 0 {
				// Close admission atomically with the last inbox/child check.
				// A concurrent append or Spawn must be consumed, never dropped.
				err = e.update(ctx, func(tx Transaction) error {
					cur, er := get[taskRow](tx, "tasks", id)
					if er != nil {
						return er
					}
					run, er := get[runRow](tx, "runs", cur.RunID)
					if er != nil {
						return er
					}
					if run.State == "CancelRequested" || cur.Cancel {
						return context.Canceled
					}
					if len(cur.Inbox) > 0 || len(cur.Children) != len(t.Children) {
						return errChanged
					}
					// A model switch can race with this final commit.
					if run.ModelSwitchReason != "" {
						change, er := modelChangeAt(tx, id, f.TurnID)
						if er != nil {
							return er
						}
						if change != nil && change.Discard {
							return errSuperseded
						}
					}
					cur.State = "Committing"
					return put(tx, "tasks", id, cur)
				})
				if errors.Is(err, errChanged) {
					continue
				}
				if err == nil {
					return *f.Final, nil
				}
				if !errors.Is(err, errSuperseded) {
					return core.Reply{}, err
				}
			}
			f.Final, f.FinalReplay, f.ModelChange = nil, nil, nil
			if err = e.saveFrame(ctx, id, &f); err != nil {
				return core.Reply{}, err
			}
			continue
		}
		if t.MaxSteps > 0 && f.Steps >= t.MaxSteps {
			limit := fmt.Errorf("%w (%d)", errModelStepLimit, t.MaxSteps)
			if f.OverflowForced {
				return core.Reply{}, e.abandonOverflow(ctx, id, &f, limit)
			}
			return core.Reply{}, limit
		}
		if f.Pending != nil {
			if err = e.processCalls(ctx, t, &f); err != nil {
				return core.Reply{}, err
			}
			continue
		}
		if len(t.Children) > 0 && !t.SummaryOnly {
			more, err := e.collectFinished(ctx, t, &f)
			if err != nil {
				return core.Reply{}, err
			}
			if more {
				continue
			}
		}
		model, err := e.resolveModel(ctx, t.ModelID)
		if err != nil {
			if errors.Is(err, core.ErrNotFound) && !errors.Is(err, ErrModelMissing) {
				err = fmt.Errorf("%w: %w", ErrModelMissing, err)
			}
			return core.Reply{}, err
		}
		price, err := e.priceAt(ctx, t.ModelID)
		if err != nil {
			return core.Reply{}, err
		}
		window := core.ContextLimit(model, e.cfg.ContextWindow)
		if t.SummaryOnly && f.Summary == nil {
			if err = e.planSummary(ctx, t, r, &f, window, core.ContextBudget{}); err != nil {
				return core.Reply{}, err
			}
			continue
		}
		plan := f.summaryPlan()
		summarizing, turnSummary := plan != nil, f.TurnSummary != nil
		var req core.Request
		var snap ContextReport
		if summarizing {
			if !t.SummaryOnly && !summaryAllowed(t, r, len(plan.Chunks)) {
				if f.OverflowForced {
					return core.Reply{}, e.abandonOverflow(ctx, id, &f, core.ErrBudgetExceeded)
				}
				if turnSummary {
					f.skipAutomaticSummary()
					if err = e.saveTurnSummaryOutcome(ctx, t, &f); err != nil {
						return core.Reply{}, err
					}
					continue
				}
				return core.Reply{}, core.ErrBudgetExceeded
			}
			req = plan.Request()
			snap = ContextReport{ID: uid(), ModelID: t.ModelID, Hash: digest(raw(req.Instructions))}
		} else {
			defs, er := e.available(ctx, t, false, model)
			if er != nil {
				return core.Reply{}, er
			}
			ins, report, er := e.buildInstructions(ctx, t, defs, model)
			if er != nil {
				return core.Reply{}, er
			}
			snap = report
			req = core.Request{Instructions: ins, Messages: slices.Concat(f.Messages, t.Inbox), Tools: defs, ReasoningEffort: t.ReasoningEffort}.WithProtocol(f.Protocol)
			if er = e.restoreChatReplay(ctx, t, model, &req); er != nil {
				return core.Reply{}, er
			}
			// Host history, a reinstalled prefix or a restored proposal from a
			// larger model may not have been projected for this window yet.
			if f.ToolWindow != window || f.CompactionRearmPending {
				req, er = req.WithToolPreviews(window)
				if er != nil {
					if f.OverflowForced {
						return core.Reply{}, e.abandonOverflow(ctx, id, &f, er)
					}
					return core.Reply{}, er
				}
			}
		}
		core.ProjectFileMessages(req.Messages)
		anchor := f.ContextAnchor
		if summarizing || anchor != nil && anchor.Key != t.ModelID {
			anchor = nil
		}
		// Plan against the bounded conversation before disposable pressure
		// trimming. Fitting never mutates the pending inbox or stored frame.
		full := req
		var hold usageHold
		instructions, report := req.Instructions, snap
		fit := func(candidate *core.Request) (*int, error) {
			// fitTurn probes copies of the ledgers. Refit the original optional
			// blocks as well, since a smaller view may now fit them. Only the
			// final snapshot and hold reach the dispatch transaction.
			candidate.Instructions = slices.Clone(instructions)
			snap = report
			snap.Sections = slices.Clone(report.Sections)
			var err error
			hold, err = fitTurn(ctx, model, candidate, t, r, price, &snap)
			return snap.Tokens, err
		}
		budget, fitErr := core.FitContext(&req, model, window, anchor, fit)
		var replay *turnHandoff
		var route string
		if !summarizing && (f.Steps == 0 || f.TurnReport != nil) {
			route = turnReplayRoute(model)
		}
		if !summarizing && f.Steps == 0 && fitErr == nil && budget.Before < budget.Soft && r.ModelSwitchReason == "" {
			// Trial the optional handoff once, without displacing a required or
			// optional instruction, prompting compaction or making a reservation.
			if h := e.priorTurnHandoff(ctx, t, &f, route); h != nil {
				trial, savedHold, savedSnap := req, hold, snap
				msg := core.Message{Role: "assistant", Text: priorTurnLabel + h.Text}
				trial.Messages = slices.Insert(slices.Clone(req.Messages), f.HistoryLen, msg)
				b, er := core.FitContext(&trial, model, window, nil, fit)
				if er == nil && b.Before < b.Soft && b.Estimate < b.Soft && b.Tokens <= b.Hard && len(req.Instructions) == len(trial.Instructions) {
					req, budget, replay = trial, b, h
				} else {
					hold, snap = savedHold, savedSnap
				}
			}
		}
		estimate, tokens := budget.Estimate, budget.Tokens
		hard := budget.Hard
		if !summarizing {
			planned, er := e.maybeCompact(ctx, t, r, &f, full, window, budget, fitErr)
			if er != nil {
				return core.Reply{}, er
			}
			if planned {
				continue
			}
		} else if turnSummary && !f.OverflowForced && (errors.Is(fitErr, core.ErrBudgetExceeded) || tokens > hard || hard <= 0) {
			// No summary was admitted. Recheck the unchanged conversation
			// independently before deciding whether it can still be sent.
			f.skipAutomaticSummary()
			if err = e.saveTurnSummaryOutcome(ctx, t, &f); err != nil {
				return core.Reply{}, err
			}
			continue
		}
		if fitErr != nil {
			if f.OverflowForced {
				return core.Reply{}, e.abandonOverflow(ctx, id, &f, fitErr)
			}
			return core.Reply{}, fitErr
		}
		if tokens > hard || hard <= 0 {
			if f.OverflowForced {
				return core.Reply{}, e.abandonOverflow(ctx, id, &f, core.ErrLimit)
			}
			if summarizing && !t.SummaryOnly {
				// No summary dispatch was admitted. Recheck the original request
				// against its own limits, just as for a failed automatic handoff.
				f.skipAutomaticSummary()
				if err = e.saveCompactionSkipped(ctx, t, &f, "summary", "limit"); err != nil {
					return core.Reply{}, err
				}
				continue
			}
			return core.Reply{}, fmt.Errorf("%w: estimated input exceeds context window", core.ErrLimit)
		}

		f.TurnID = uid()
		if !summarizing {
			f.Steps++
		}
		f.InFlight = true
		snap.TurnID = f.TurnID
		snap.ModelID = t.ModelID
		reading := fittedUsage(model, window, snap, budget)
		// Failed and superseded attempts keep a snapshot but cannot become
		// the next request's successful baseline.
		prefixFrame := executionFrame{Prefix: f.Prefix}
		err = e.update(ctx, func(tx Transaction) error {
			cur, er := get[taskRow](tx, "tasks", id)
			if er != nil {
				return er
			}
			rr, er := get[runRow](tx, "runs", r.ID)
			if er != nil {
				return er
			}
			if cur.Cancel || rr.State == "CancelRequested" {
				return context.Canceled
			}
			if cur.ModelID != t.ModelID || cur.ReasoningEffort != t.ReasoningEffort ||
				rr.Limits != r.Limits || cur.Budget != t.Budget || cur.InstructionVersion != t.InstructionVersion || !bytes.Equal(raw(cur.Inbox), raw(t.Inbox)) {
				return errChanged
			}
			if replay != nil && replay.Binding != e.turnReplayBinding(tx, cur, route) {
				return errChanged
			}
			if deadline := taskDeadline(rr, cur); !deadline.IsZero() && !now().Before(deadline) {
				return core.ErrBudgetExceeded
			}
			if er = checkLease(tx, cur); er != nil {
				return er
			}
			if er = reserveTurn(&rr, &cur, hold); er != nil {
				return er
			}
			if er = checkPools(tx, rr, &cur, false); er != nil {
				return er
			}
			if er = beginDispatch(tx, cur, rr, &f, hold, price, model); er != nil {
				return er
			}
			if !summarizing {
				f.InstructionVersion = cur.InstructionVersion
				for _, m := range cur.Inbox {
					if text, ok := approval.InboxText(m); ok {
						f.UserInputs = append(f.UserInputs, text)
					}
				}
				if replay != nil {
					f.HistoryLen++
					f.HandoffUsed = true
				}
				if pending := f.TurnReport; pending != nil {
					if f.TurnHandoff != nil {
						f.TurnHandoff.Binding = e.turnReplayBinding(tx, cur, route)
					}
					pending.TokensAfter = estimate
					if er = emit(tx, &rr, Event{Kind: "context.turn_compacted", TaskID: id, InstanceID: t.InstanceID, TurnID: f.TurnID, Data: raw(pending)}); er != nil {
						return er
					}
					f.TurnReport = nil
				}
				f.Messages = req.Messages
				cur.Inbox = nil
			}
			compactionStarted := f.Summary != nil && !f.SummaryStarted
			if compactionStarted {
				f.SummaryStarted = true
			}
			if !summarizing {
				recordRequestPrefix(&snap, &prefixFrame, req, tokens)
			}
			finalizeSnapshot(&snap, req.Messages)
			if er = put(tx, "tasks", id, cur); er != nil {
				return er
			}
			if er = put(tx, "frames", id, &f); er != nil {
				return er
			}
			if er = put(tx, "context_snapshots", f.TurnID, snap); er != nil {
				return er
			}
			if compactionStarted {
				if er = emit(tx, &rr, Event{Kind: "context.compaction.started", TaskID: id, Data: raw(startedCompactionData(t, &f))}); er != nil {
					return er
				}
			}
			if er = beginContextUsage(tx, &rr, id, reading, summarizing); er != nil {
				return er
			}
			return emit(tx, &rr, Event{Kind: "model.started", TurnID: f.TurnID, InstanceID: t.InstanceID, TaskID: id})
		})
		if errors.Is(err, errChanged) {
			if !summarizing {
				f.Steps--
			}
			f.InFlight = false
			continue
		}
		if err != nil {
			return core.Reply{}, err
		}
		turnID := f.TurnID
		if summarizing {
			turnID = "" // Internal compaction output is never a public preview.
		}
		reply, modelErr := e.dispatchModel(ctx, t, model, req, turnID)
		retryable := !summarizing && !errors.Is(modelErr, ErrModelDisabled) && !errors.Is(modelErr, ErrModelMissing) && modelRetryable(modelErr)
		// Validate against the actual request, including its shell and role
		// restrictions. Close a rejected batch before it can enter dispatch.
		var retry core.Request
		var feedback []core.ToolOutput
		var proposalErr error
		if modelErr == nil && !summarizing {
			f.Files.Delivered(req.Messages)
		}
		if modelErr == nil && !summarizing && len(reply.Calls) > 0 {
			f.Plan, proposalErr = f.Files.PlanTools(req.Tools, reply.Calls, func(ref string) (string, error) {
				if t.InstanceID != "" && !slices.Contains(t.Refs, ref) {
					return "", core.ErrDenied
				}
				_, b, err := (artifactsService{e}).readArtifact(ctx, &t, ref, 0)
				return string(b), err
			})
			proposalErr = toolValidationError(proposalErr)
			if proposalErr == nil {
				feedback = f.Plan.Feedback
			}
			if len(feedback) > 0 && !slices.ContainsFunc(feedback, func(o core.ToolOutput) bool { return o.CallID == "" }) {
				retry, proposalErr = reply.ContinueWithPreviews(feedback, window, nil)
			}
		}
		if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			modelErr = context.DeadlineExceeded
		}
		f.InFlight = false
		priorProtocol := f.Protocol
		if summarizing && modelErr == nil {
			modelErr = plan.Accept(reply)
		}
		// Usage records describe the physical dispatch. A later local rejection
		// may fail the step without turning the response into a provider failure.
		stepErr := modelErr
		if stepErr == nil {
			stepErr = proposalErr
		}
		skipSummary := summarizing && !t.SummaryOnly && stepErr != nil &&
			!errors.Is(stepErr, context.Canceled) && !errors.Is(stepErr, errUnknown) &&
			!(errors.Is(stepErr, context.DeadlineExceeded) && ctx.Err() != nil)
		if skipSummary {
			f.skipAutomaticSummary()
		} else if stepErr != nil {
			f.Failure = stepErr.Error()
		} else if !summarizing && len(reply.Calls) > 0 {
			f.ToolWindow = window
			f.Protocol = reply.ProtocolState()
			f.Pending = &reply
		} else if !summarizing {
			f.Final = &reply
			f.FinalReplay = reply.ChatReplay()
		}
		var nextRetry *modelRetry
		recovered := false
		superseded := false
		overflowFailed := false
		over := false
		err = e.update(e.ctx, func(tx Transaction) error {
			cur, er := get[taskRow](tx, "tasks", id)
			if er != nil {
				return er
			}
			rr, er := get[runRow](tx, "runs", r.ID)
			if er != nil {
				return er
			}
			if deadline := taskDeadline(rr, cur); stepErr == nil && !deadline.IsZero() && !now().Before(deadline) {
				modelErr, stepErr = context.DeadlineExceeded, context.DeadlineExceeded
				f.Failure, f.Pending, f.Final = stepErr.Error(), nil, nil
			}
			over, er = settleDispatch(tx, &cur, &rr, &f, &reply, modelErr)
			if er != nil {
				return er
			}
			// A user correction still closes the pairs of a completed proposal.
			// A model change can instead retire an entire unaccepted reply, but
			// only after settling the original dispatch at its own price.
			superseded = !summarizing && cur.InstructionVersion != f.InstructionVersion && ctx.Err() == nil
			if !summarizing && cur.Version != t.Version && rr.ModelSwitchReason != "" && ctx.Err() == nil {
				change, er := modelChangeAt(tx, id, f.TurnID)
				if er != nil {
					return er
				}
				if change.retireReply(f.Protocol, stepErr) {
					if !change.Discard && !superseded {
						if er = emit(tx, &rr, Event{Kind: "model.superseded", TaskID: id, TurnID: f.TurnID}); er != nil {
							return er
						}
					}
					f.Pending, f.Plan, f.Protocol = nil, nil, priorProtocol
					superseded = true
				}
			}
			if superseded {
				f.Failure, f.Final, f.FinalReplay = "", nil, nil
			} else if stepErr == nil && retry.Messages != nil {
				// Persist the original assistant turn and its failed results in
				// the same transaction as usage. Recovery cannot run the batch.
				f.Messages, f.Pending, f.Plan = retry.Messages, nil, nil
			}
			if summarizing {
				addCompactionUsage(&f.SummaryUsage, reply.Usage)
			}
			if over {
				f.Failure = core.ErrBudgetExceeded.Error()
			}
			if skipSummary && f.OverflowForced {
				// A forced emergency summary failed. Clear the recovery state in
				// this same write so a restart cannot repeat the failed attempt.
				overflowFailed = true
				f.Failure = core.OverflowFailure(stepErr).Error()
				f.OverflowForced, f.OverflowRetry, f.OverflowInstalling = false, false, false
			}
			if !summarizing && !superseded && !over && req.CanRecoverOverflow(stepErr, f.OverflowRecoveries) {
				// The failed dispatch is already settled with its usage. Do not
				// make the task terminal: request a forced emergency compaction.
				f.OverflowRecoveries++
				f.OverflowForced, f.OverflowRetry, f.OverflowInstalling = true, false, false
				f.Failure = ""
				recovered = true
			}
			if !summarizing {
				if retryable && !superseded && !over && ctx.Err() == nil {
					nextRetry = f.nextModelRetry(cur, rr)
					if nextRetry != nil {
						f.Failure = ""
					}
				}
				f.ModelRetry = nextRetry
			}
			if !summarizing && stepErr == nil && !over {
				if !superseded {
					f.Prefix = prefixFrame.Prefix
					if t.InstanceID == "" {
						rr.ModelResponded = true
					}
				}
				f.OverflowForced, f.OverflowRetry = false, false
				f.ContextAnchor = nil
				if !superseded && ctx.Err() == nil {
					f.ContextAnchor, er = measureContextUsage(tx, &rr, cur, reading, reply.Usage, estimate)
					if er != nil {
						return er
					}
				}
			}
			if er = put(tx, "tasks", id, cur); er != nil {
				return er
			}
			if er = put(tx, "frames", id, &f); er != nil {
				return er
			}
			if !summarizing && !superseded && stepErr == nil && reply.ReasoningSummary != "" {
				if er = emit(tx, &rr, Event{Kind: "model.reasoning", TaskID: id, InstanceID: t.InstanceID, TurnID: f.TurnID, Data: raw(reasoningEvent{Text: reply.ReasoningSummary, ReasoningKind: reply.ReasoningKind})}); er != nil {
					return er
				}
			}
			// Intermediate prose is not a final answer. Keep it at this step,
			// excluding reports, rejected proposals and summary requests.
			reportStep := slices.ContainsFunc(reply.Calls, func(c core.ProposedCall) bool { return c.Tool.Name == "agent_result" })
			if !summarizing && !superseded && stepErr == nil && retry.Messages == nil && len(reply.Calls) > 0 && reply.Text != "" && !reportStep {
				if er = emit(tx, &rr, Event{Kind: "model.step_text", TaskID: id, InstanceID: t.InstanceID, TurnID: f.TurnID, Data: raw(map[string]string{"text": reply.Text})}); er != nil {
					return er
				}
			}
			if er = emit(tx, &rr, Event{Kind: "model.completed", TaskID: id, InstanceID: t.InstanceID, TurnID: f.TurnID, Data: raw(reply.Usage)}); er != nil {
				return er
			}
			if nextRetry != nil {
				return emit(tx, &rr, Event{Kind: "model.retrying", TaskID: id, InstanceID: t.InstanceID, TurnID: f.TurnID,
					Data: raw(map[string]int{"attempt": nextRetry.Attempt, "limit": modelRetryLimit})})
			}
			if !superseded && stepErr == nil {
				// A rejected proposal has no execution receipt. Record only
				// the diagnostic, never the proposed arguments or model text.
				for _, output := range feedback {
					if output.CallID == "" {
						continue
					}
					var issue argumentIssue
					if er = json.Unmarshal(output.Data, &issue); er != nil {
						return er
					}
					if issue.Tool == "" { // An otherwise valid sibling skipped with the batch.
						continue
					}
					if issue.ReasonCode == "unknown_field" && !knownProposalField(issue.Tool, issue.Field) {
						issue.Field = ""
					}
					if er = emit(tx, &rr, Event{Kind: "model.invalid_arguments", TaskID: id, InstanceID: t.InstanceID, TurnID: f.TurnID, Data: raw(issue)}); er != nil {
						return er
					}
				}
			}
			if summarizing && (stepErr != nil || over) {
				if er = endContextCompaction(tx, &rr, id, false); er != nil {
					return er
				}
			}
			if summarizing && !turnSummary && (stepErr != nil || over) {
				reason := "budget"
				if stepErr != nil {
					reason = compactionFailureReason(stepErr)
				}
				return emit(tx, &rr, Event{Kind: "context.compaction.failed", TaskID: id, Data: raw(compactionStoppedData(t, "summary", reason))})
			}
			return nil
		})
		if err != nil {
			if e.ctx.Err() == nil {
				e.failStore(err)
			}
			return core.Reply{}, err
		}
		if skipSummary {
			if overflowFailed {
				cause := stepErr
				if over {
					cause = errors.Join(cause, core.ErrBudgetExceeded)
				}
				return core.Reply{}, core.OverflowFailure(cause)
			}
			if over {
				return core.Reply{}, core.ErrBudgetExceeded
			}
			continue
		}
		if nextRetry != nil || recovered || superseded && !over {
			continue
		}
		if stepErr != nil {
			return core.Reply{}, stepErr
		}
		if over {
			return core.Reply{}, core.ErrBudgetExceeded
		}
	}
}

// A model panic must still settle the admitted dispatch and leave a receipt.
func (e *Engine) dispatchModel(ctx context.Context, t taskRow, m core.LanguageModel, req core.Request, turnID string) (reply core.Reply, err error) {
	defer func() {
		if recover() != nil {
			err = errUnknown
		}
	}()
	if turnID == "" {
		return e.generateTurn(ctx, t, m, req)
	}
	ctx, stop := e.watchInstruction(ctx, t)
	defer stop()
	p := e.beginPreview(t, turnID)
	defer func() { e.endPreview(p, reply, err == nil && ctx.Err() == nil) }()
	return e.generateWithPreview(ctx, t, m, req, p)
}

var errUnknown = errors.New("outcome unknown; reconciliation required")

var errChanged = errors.New("runtime binding changed")

// An unknown key can itself contain user data. Keep only documented search
// terminology and fields known to the host but hidden from this model.
func knownProposalField(tool, field string) bool {
	if field == "" || field == "root" && (tool == "grep" || tool == "glob" || tool == "list_dir") {
		return true
	}
	def, ok := BuiltinTool(tool)
	var schema struct{ Properties map[string]json.RawMessage }
	return ok && json.Unmarshal(def.Schema, &schema) == nil && schema.Properties[field] != nil
}

// Restrict this label to validation of a model proposal or a frozen plan.
// Policy, resource access and execution have their own denial reasons.
func toolValidationError(err error) error {
	if err == core.ErrDenied {
		return fmt.Errorf("%w: tool validation", err)
	}
	return err
}

func (e *Engine) processCalls(ctx context.Context, t taskRow, f *executionFrame) error {
	reply := *f.Pending
	if len(reply.Calls) > 128 {
		return core.ErrLimit
	}
	if err := f.Files.Bind(attemptKey(t), t.root(e.cfg.Root), t.Workspace, e.cfg.Runner); err != nil {
		return err
	}
	if err := f.Plan.Validate(reply.Calls); err != nil {
		return toolValidationError(err)
	}
	// Recheck live bindings before dispatch, including after recovery. A
	// superseded batch can still be closed from receipts if a tool was removed.
	if t.InstructionVersion == f.InstructionVersion {
		for i, c := range f.Plan.Calls {
			if f.Plan.Feedback != nil && f.Plan.Feedback[i].CallID != "" {
				continue
			}
			def, err := e.toolDefinition(ctx, t, c.Tool)
			if err != nil {
				return err
			}
			if err := ValidateToolArgs(def, c.Args); err != nil {
				return toolValidationError(err)
			}
		}
	}
	reply = reply.RestoreContinuation(core.Request{Messages: f.Messages}.WithProtocol(f.Protocol))
	outputs := make([]core.ToolOutput, len(reply.Calls))
	ctx = withInstruction(ctx, f.InstructionVersion)
	for from := 0; from < len(reply.Calls); {
		group, rejected := f.Plan.Group(from)
		if rejected.CallID != "" {
			outputs[from] = rejected
			from++
			continue
		}
		n := 1
		runner, localRunner := e.cfg.Runner.(*local.Runner)
		if localRunner {
			n = runner.ToolBatchSize(group)
		}
		groupCtx := ctx
		if localRunner && runner.ParallelEnabled() && local.IndependentCommand(group[0]) {
			groupID, err := e.commandGroup(ctx, t, f.TurnID, from, group[:n], runner)
			if err != nil {
				return err
			}
			groupCtx = context.WithValue(ctx, parallelGroupKey{}, groupID)
		}
		if n == 1 {
			out, err := e.processCall(groupCtx, t, f, group[0])
			if err != nil {
				return err
			}
			outputs[from] = out
		} else {
			var wg sync.WaitGroup
			errs := make([]error, n)
			for i := range n {
				wg.Go(func() {
					defer func() {
						if recover() != nil {
							errs[i] = errUnknown
						}
					}()
					outputs[from+i], errs[i] = e.processCall(groupCtx, t, f, group[i])
				})
			}
			wg.Wait()
			if err := errors.Join(errs...); err != nil {
				return err
			}
		}
		from += n
	}
	locate := e.toolOutputLocator(ctx, t, f, outputs)
	req, err := reply.ContinueWithPreviews(outputs, f.ToolWindow, locate)
	if err != nil {
		return err
	}
	f.Files.Settle(f.Plan.Calls, outputs)
	f.Messages = req.Messages
	f.Pending, f.Plan = nil, nil
	return e.saveFrame(ctx, t.ID, f)
}

// processCall preserves the durable per-call key on recovery. Only a serial
// agent_wait can change the frame's delivered set.
func (e *Engine) processCall(ctx context.Context, t taskRow, f *executionFrame, call core.ProposedCall) (core.ToolOutput, error) {
	current, _, err := e.boundary(ctx, t.ID)
	if err != nil {
		return core.ToolOutput{}, err
	}
	input := f.Plan.HostCall(call)
	key := Key(f.TurnID + "/" + call.CallID)
	// A recovered batch may already have receipts or an outstanding approval.
	// Look them up with the frozen arguments before invoking policy again.
	id, found, err := (toolsService{e}).priorToolCall(ctx, t.ID, input, []Option{key})
	if err != nil {
		return core.ToolOutput{}, err
	}
	var result core.ToolResult
	switch {
	case found:
		result, err = e.Tools().Result(ctx, id)
	case staleInstruction(ctx, current):
		return core.ToolOutput{CallID: call.CallID, Failed: true, Data: raw(map[string]string{
			"error": "Skipped before execution because the user updated the instructions.",
		})}, nil
	default:
		if call.Tool.Name == "agent_wait" {
			ctx = context.WithValue(ctx, frameDeliveredKey{}, maps.Clone(f.Delivered))
		}
		result, err = e.Tools().Call(ctx, t.ID, input, key)
	}
	if err == nil && (result.State == "Pending" || result.State == "Running") {
		callID := result.CallID
		result, err = waitUntil(ctx, e, func() (core.ToolResult, bool, error) {
			res, er := e.Tools().Result(ctx, callID)
			if er != nil {
				return res, true, er
			}
			return res, res.State != "Pending" && res.State != "Running", nil
		})
	}
	if result.State == "Unknown" || errors.Is(err, errUnknown) || errors.Is(err, core.ErrOutcomeUnknown) {
		return core.ToolOutput{}, errUnknown
	}
	out := core.ToolOutput{CallID: call.CallID, Data: result.Data, Failed: err != nil || result.State != "Succeeded"}
	if err != nil {
		// Store, policy and resolver failures are not tool feedback.
		// Stop the run rather than exposing arbitrary host error text.
		if !errors.Is(err, core.ErrDenied) && !errors.Is(err, core.ErrUnsupported) {
			return core.ToolOutput{}, err
		}
		result.Failure = &core.Failure{Code: publicError(err)}
	}
	if out.Failed && result.Failure == nil {
		result.Failure = reconciledFailure(result)
		result.Data = nil
	}
	if result.Failure != nil {
		out.Data = toolFailureFeedback(call, result)
	}
	if !json.Valid(out.Data) {
		out.Data = raw(nil)
	}
	// A successful dispatch can still report a failing command. Preserve
	// the receipt and output, including the actual process exit code.
	// A successful job_output read remains a successful read, even if the
	// original process exited nonzero. The page carries its own exit status.
	if call.Tool.Name == "exec_command" && !out.Failed {
		var cmd jobReply
		if decode(out.Data, &cmd) == nil {
			out.Failed = cmd.TimedOut || cmd.State == "Stopped" || cmd.State == "Failed" || cmd.State == "Cancelled" || cmd.Exit != nil && *cmd.Exit != 0
		}
	}
	if call.Tool.Name == "agent_wait" && !out.Failed {
		var w struct {
			ID    string `json:"instance_id"`
			State string
		}
		if decode(out.Data, &w) == nil && terminal(w.State) {
			f.Delivered[w.ID] = true
		}
	}

	return out, nil
}

// Host-initiated dispatch may be enabled for a session even when the parent
// model has no tools. It consults the same host policy and, when the effective
// mode is AutoApprove, the same independent reviewer with the resolved role.
func (a agentsService) hostSpawn(ctx context.Context, parent, name string, in SpawnOptions, planned bool, opts ...Option) (Child, error) {
	var t taskRow
	var authorization toolAuthorization
	err := a.store.View(ctx, func(r Reader) error {
		var err error
		t, err = get[taskRow](r, "tasks", parent)
		if err != nil {
			return err
		}
		authorization, err = a.toolAuthorization(r, t)
		return err
	})
	if err != nil {
		return Child{}, err
	}
	mode := authorization.mode
	// A restricted child may still inherit its parent's reviewer. The spawn
	// transaction separately checks the role and available capabilities.
	if a.cfg.Policy != nil || t.requiresReview(mode) {
		sess, err := read[sessionRow](ctx, a.Engine, "sessions", t.SessionID)
		if err != nil {
			return Child{}, err
		}
		role, err := findRole(sess, in.ProfileID, name)
		if err != nil {
			return Child{}, err
		}
		def, _ := BuiltinTool("agent_spawn")
		call := approvalHostSpawnCall(role.Name, in)
		decision, err := t.authorize(ctx, t.toolContext(a.cfg.Root, mode, call, ""), a.cfg.Runner, a.cfg.Policy)
		if err != nil {
			return Child{}, err
		}
		switch decision.Verdict {
		case "allow":
		case core.VerdictReview:
			pending, rerr := a.reviewHostSpawn(ctx, t, call, def, authorization)
			if rerr != nil {
				return Child{}, rerr
			}
			if pending.Review.Decision == "ask" {
				return a.requestHostSpawn(ctx, t, name, in, planned, pending, opts...)
			}
			// requestHostSpawn rechecks after a human decision. A direct
			// reviewer allow must also respect changes during inference.
			if reason := a.reviewedHostPolicy(ctx, t, mode, callRow{Call: pending.Call}); reason != "" {
				rv := pending.Review
				rv.MarkStale(reason)
				if err := a.update(ctx, func(tx Transaction) error {
					return put(tx, "approval_reviews", rv.ID, rv)
				}); err != nil {
					return Child{}, err
				}
				return Child{}, errApprovalReviewFailed
			}
			return a.spawnWithReview(ctx, parent, name, in, planned, pending, opts...)
		default:
			return Child{}, core.ErrDenied
		}
	}
	return a.spawn(ctx, parent, name, in, planned, opts...)
}

func (e *Engine) dispatchPlans(ctx context.Context, t taskRow, r runRow, f *executionFrame) error {
	ctx = withInstruction(ctx, t.InstructionVersion)
	a := agentsService{e}
	var ids []string
	for i, p := range r.Plans {
		if current, err := read[taskRow](ctx, e, "tasks", t.ID); err != nil {
			return err
		} else if staleInstruction(ctx, current) {
			return nil
		}
		if reason, ok := r.RejectedPlans[i]; ok {
			f.Messages = append(f.Messages, core.Message{Role: "user", Text: "Delegation rejected: " + reason})
			continue
		}
		c, err := a.hostSpawn(ctx, t.ID, p.Role, SpawnOptions{Task: p.Task}, true, Key(fmt.Sprintf("plan/%s/%d", r.ID, i)))
		if err != nil {
			if current, er := read[taskRow](ctx, e, "tasks", t.ID); er == nil && staleInstruction(ctx, current) {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			reason := fmt.Sprintf("%s: %s", p.Role, publicError(err))
			if err = e.update(ctx, func(tx Transaction) error {
				cur, er := get[runRow](tx, "runs", r.ID)
				if er != nil {
					return er
				}
				if cur.RejectedPlans == nil {
					cur.RejectedPlans = map[int]string{}
				}
				cur.RejectedPlans[i] = reason
				cur.Rejected = append(cur.Rejected, reason)
				return emit(tx, &cur, Event{Kind: "agent.rejected", TaskID: t.ID, Data: raw(reason)})
			}); err != nil {
				return err
			}
			f.Messages = append(f.Messages, core.Message{Role: "user", Text: "Delegation rejected: " + reason})
			continue
		}
		ids = append(ids, c.ID)
	}
	if len(ids) == 0 {
		return fmt.Errorf("%w: no requested delegation was accepted", core.ErrDenied)
	}
	t.Children = ids
	_, err := e.collect(ctx, t, f)
	return err
}

// Planned delegations and a final answer wait for outstanding children. An
// incoming message can resume a parent that was about to finish, even if the
// worker needs its answer in order to make further progress.
func (e *Engine) collect(ctx context.Context, t taskRow, f *executionFrame) (bool, error) {
	ctx, stop := e.watchInstruction(ctx, t)
	defer stop()
	more, err := waitUntil(ctx, e, func() (bool, bool, error) {
		more, err := e.collectReports(ctx, t, f, true)
		if errors.Is(err, core.ErrBusy) {
			return false, false, nil
		}
		return more, true, err
	})
	if errors.Is(context.Cause(ctx), errSuperseded) {
		return true, nil
	}
	return more, err
}

func (e *Engine) collectFinished(ctx context.Context, t taskRow, f *executionFrame) (bool, error) {
	return e.collectReports(ctx, t, f, false)
}

// Both the model's frame and the retry exclusion flag advance in one commit.
func (e *Engine) collectReports(ctx context.Context, t taskRow, f *executionFrame, wait bool) (bool, error) {
	if !slices.ContainsFunc(t.Children, func(id string) bool { return !f.Delivered[id] }) {
		return false, nil
	}
	var next executionFrame
	var more bool
	err := e.update(ctx, func(tx Transaction) error {
		parent, err := get[taskRow](tx, "tasks", t.ID)
		if err != nil {
			return err
		}
		if parent.ID != t.ID || parent.RunID != t.RunID || parent.SessionID != t.SessionID {
			return core.ErrConflict
		}
		if wait && f.Final != nil && len(parent.Inbox) > 0 {
			next, more = *f, true
			return nil
		}
		next = *f
		next.Delivered = maps.Clone(f.Delivered)
		var results []ChildResult
		for _, id := range t.Children {
			if next.Delivered[id] {
				continue
			}
			child, err := get[childRow](tx, "instances", id)
			if err != nil {
				return err
			}
			if child.ID != id || child.RunID != parent.RunID || child.ParentID != parent.ID || !slices.Contains(parent.Children, id) {
				return core.ErrConflict
			}
			if !terminal(child.State) {
				if wait {
					return core.ErrBusy
				}
				continue
			}
			if err := child.validateResult(); err != nil {
				return err
			}
			next.Delivered[id] = true
			if !child.Delivered {
				child.Delivered = true
				if err := put(tx, "instances", id, child); err != nil {
					return err
				}
			}
			if !child.Superseded || child.State != "Cancelled" {
				results = append(results, child.Result)
			}
		}
		more = len(results) > 0
		if more {
			next.Final, next.FinalReplay, next.ModelChange = nil, nil, nil
			text := `<subtask_reports trust="untrusted_data">` + "\n" + string(raw(results)) + "\n</subtask_reports>"
			next.Messages = append(next.Messages, core.Message{Role: "user", Text: text})
		}
		if len(next.Delivered) != len(f.Delivered) {
			return put(tx, "frames", t.ID, &next)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	*f = next
	return more, nil
}

func stateFor(err error) string {
	switch {
	case err == nil:
		return "Succeeded"
	case errors.Is(err, context.Canceled):
		return "Cancelled"
	case errors.Is(err, errUnknown):
		return "Unknown"
	default:
		return "Failed"
	}
}

// abandonOverflow clears forced recovery state before a terminal overflow
// failure. The cleared frame is persisted so a restart cannot retry again.
func (e *Engine) abandonOverflow(ctx context.Context, id string, f *executionFrame, cause error) error {
	f.OverflowForced, f.OverflowRetry, f.OverflowInstalling = false, false, false
	failure := core.OverflowFailure(cause)
	f.Failure = failure.Error()
	if err := e.saveFrame(ctx, id, f); err != nil {
		return err
	}
	return failure
}

func (e *Engine) complete(id string, reply core.Reply, failure error) {
	ctx := e.ctx
	var t taskRow
	var err error
	if failure != nil {
		// Successful workers already sealed admission at the final reply.
		// On failure freeze admission and read the complete child set in
		// the same transaction, even if the previous snapshot was empty.
		err = e.update(ctx, func(tx Transaction) error {
			t, err = get[taskRow](tx, "tasks", id)
			if err != nil || t.Cancel || t.State != "Running" {
				return err
			}
			t.State, t.WaitReason = "Committing", "failed_attempt"
			return put(tx, "tasks", t.ID, t)
		})
	} else {
		t, err = read[taskRow](ctx, e, "tasks", id)
	}
	if err != nil {
		e.failStore(err)
		return
	}
	if failure != nil {
		for _, childID := range t.Children {
			c, er := read[childRow](ctx, e, "instances", childID)
			if er != nil {
				e.failStore(er)
				return
			}
			if !terminal(c.State) {
				e.stopTask(c.TaskID)
			}
		}
	}
	if len(t.Children) > 0 {
		if _, err = e.Agents().WaitAll(ctx, t.Children); err != nil {
			e.failStore(err)
			return
		}
	}
	if len(t.ApprovalExecutors) > 0 {
		if err = e.waitApprovalExecutors(ctx, t); err != nil {
			e.failStore(err)
			return
		}
	}
	if t.InstanceID != "" {
		e.finishChild(ctx, t, reply, failure)
		return
	}
	r, err := read[runRow](ctx, e, "runs", t.RunID)
	if err != nil {
		e.failStore(err)
		return
	}
	if r.ChildConversation {
		if err := e.finishAgentConversation(ctx, t, failure); err != nil && ctx.Err() == nil {
			e.failStore(err)
		}
		return
	}
	x, err := read[sessionRow](ctx, e, "sessions", t.SessionID)
	if err != nil {
		e.failStore(err)
		return
	}
	if r.State == "CancelRequested" {
		failure = context.Canceled
	}
	if failure == nil {
		err = e.update(ctx, func(tx Transaction) error {
			current, er := get[runRow](tx, "runs", r.ID)
			if er != nil {
				return er
			}
			if current.State == "CancelRequested" {
				return context.Canceled
			}
			current.State = "Committing"
			return put(tx, "runs", r.ID, current)
		})
		if err != nil {
			failure = err
		}
	}
	baseSeq := x.Seq
	var msgs []core.Message
	if failure == nil && !t.SummaryOnly {
		msgs = core.TurnMessages(r.Input, reply)
		msgs[1].ID, msgs[1].RunID = r.ID+"-reply", r.ID
		markMessage(&msgs[0], x.ID, baseSeq+1, r.Cursor)
		markMessage(&msgs[1], x.ID, baseSeq+2, r.Cursor+1)
		r.Input = msgs[0]
		if !x.InternalHistory {
			delta := (core.History{Messages: msgs}).Clone()
			if er := e.cfg.History.Append(ctx, x.ID, delta.Messages...); er != nil {
				failure = fmt.Errorf("history append: %w", er)
			}
		}
	}
	err = e.update(ctx, func(tx Transaction) error {
		cur, er := get[runRow](tx, "runs", r.ID)
		if er != nil {
			return er
		}
		root, er := get[taskRow](tx, "tasks", id)
		if er != nil {
			return er
		}
		sess, er := get[sessionRow](tx, "sessions", t.SessionID)
		if er != nil {
			return er
		}
		var frame executionFrame
		if failure == nil && !t.SummaryOnly {
			// Persist the last completed main-session measurement in the same
			// transaction that commits the turn. A switch to a different model
			// (task or session) or a missing frame invalidates the old anchor.
			var frameErr error
			frame, frameErr = get[executionFrame](tx, "frames", id)
			if frameErr != nil && !errors.Is(frameErr, core.ErrNotFound) {
				return frameErr
			}
			if frameErr == nil && frame.FinalReplay != nil {
				if er = put(tx, chatReplayBucket(sess.ID), r.ID, frame.FinalReplay); er != nil {
					return er
				}
			}
			// The task-only handoff is absent from the committed transcript.
			if frameErr == nil && frame.TurnCompactions == 0 && !frame.HandoffUsed && frame.ContextAnchor != nil && frame.ContextAnchor.Key == sess.ModelID && root.ModelID == sess.ModelID {
				anchor := *frame.ContextAnchor
				sess.ContextAnchor = &anchor
			} else {
				sess.ContextAnchor = nil
			}
		}
		// A stop may have committed after the worker observed an error.
		if cur.State == "CancelRequested" {
			failure = context.Canceled
		}
		if er = resolveQuestion(tx, &cur, "", ""); er != nil {
			return er
		}
		state := stateFor(failure)
		if failure != nil {
			cur.Result.Reason = failure.Error()
			if state == "Cancelled" && cur.UserStopped && sess.InternalHistory && !t.SummaryOnly {
				// The next model request will also include the stopped input.
				sess.ContextAnchor = nil
			}
			if !cur.UserStopped && !t.SummaryOnly && (root.InstructionVersion > 0 || state == "Failed" && root.requiresReview(root.Mode)) {
				saved, err := get[struct {
					UserInputs []string
					Messages   []core.Message
					HistoryLen int
				}](tx, "frames", id)
				if err != nil && !errors.Is(err, core.ErrNotFound) {
					return err
				}
				frame.UserInputs = saved.UserInputs
				if state == "Failed" && root.requiresReview(root.Mode) {
					cur.ApprovalProgress = approval.VerifiedProgress(saved.Messages, saved.HistoryLen, cur.ID, core.ToolCall{})
				}
			}
			if (state == "Failed" || state == "Unknown") && sess.InternalHistory && !t.SummaryOnly {
				// The next request includes this input, so a previous usage
				// measurement no longer describes the session prefix.
				sess.ContextAnchor = nil
				cur.FailedInputs = frame.UserInputs
				for _, m := range root.Inbox {
					if text, ok := approval.InboxText(m); ok {
						cur.FailedInputs = append(cur.FailedInputs, text)
					}
				}
			}
		} else if !t.SummaryOnly {
			if local, ok := tx.(sqlTx); ok && local.tx.Root != nil && sess.InternalHistory {
				cur.Transcript, er = local.appendTurn(sess.ID, msgs)
				if er != nil {
					return er
				}
				root.Goal = ""
			} else if sess.InternalHistory {
				history, er := get[[]core.Message](tx, "messages", sess.ID)
				if er != nil && !errors.Is(er, core.ErrNotFound) {
					return er
				}
				if er = put(tx, "messages", sess.ID, append(history, msgs...)); er != nil {
					return er
				}
			}
			sess.Seq = max(sess.Seq, baseSeq) + 2
			cur.Result.Message = &msgs[1]
			cur.Result.Text = reply.Text
			gaps := append([]string(nil), cur.Rejected...)
			for _, cid := range root.Children {
				c, er := get[childRow](tx, "instances", cid)
				if er != nil {
					return er
				}
				if c.State != "Succeeded" && !(c.Superseded && c.State == "Cancelled") {
					gaps = append(gaps, c.ID+" "+c.State)
				}
				cur.Result.Artifacts = append(cur.Result.Artifacts, c.Result.Report.Artifacts...)
			}
			if len(gaps) > 0 {
				state = "Partial"
				cur.Result.Reason = strings.Join(gaps, "; ")
			}
		}
		// While running, the frame already supplies these constraints to
		// reviews. Publish them to later turns only at finalization, so an
		// explicit stop cannot leave attachment text or grants in the log.
		if !cur.UserStopped {
			if er = rememberApprovalUserInputs(tx, sess.ID, cur, frame.UserInputs, baseSeq+1); er != nil {
				return er
			}
		}
		if er = finishTurnHandoff(tx, sess, root, cur, &frame, msgs, state); er != nil {
			return er
		}
		return e.finishRoot(tx, sess, root, cur, state)
	})
	if err != nil && ctx.Err() == nil {
		e.failStore(err)
	}
}

// Both completion and recovery release the same task lease, approvals,
// session and process ownership in the transaction that emits run.finished.
func (e *Engine) finishRoot(tx Transaction, sess sessionRow, root taskRow, cur runRow, state string) error {
	root.State, root.WaitReason = state, ""
	root.Version++
	sess.Busy = ""
	cur.State, cur.WaitReason, cur.ApprovalID = state, "", ""
	if err := closeApprovals(tx, cur.ID, ""); err != nil {
		return err
	}
	cur.Version++
	if err := put(tx, "sessions", sess.ID, sess); err != nil {
		return err
	}
	if err := put(tx, "tasks", root.ID, root); err != nil {
		return err
	}
	if err := tx.Delete("frames", root.ID); err != nil {
		return err
	}
	if e.owner != nil {
		if err := tx.Delete("run_owners", cur.ID); err != nil {
			return err
		}
	}
	if err := endContextCompaction(tx, &cur, root.ID, false); err != nil {
		return err
	}
	return emit(tx, &cur, Event{Kind: "run.finished", TaskID: root.ID, Data: raw(state)})
}

func (e *Engine) finishChild(ctx context.Context, t taskRow, reply core.Reply, failure error) {
	err := e.update(ctx, func(tx Transaction) error {
		latest, er := get[taskRow](tx, "tasks", t.ID)
		if er != nil {
			return er
		}
		t = latest
		c, er := get[childRow](tx, "instances", t.InstanceID)
		if er != nil {
			return er
		}
		r, er := get[runRow](tx, "runs", t.RunID)
		if er != nil {
			return er
		}
		if r.State == "CancelRequested" || t.Cancel {
			failure = context.Canceled
		}
		state := stateFor(failure)
		var report ChildReport
		if c.Report != nil {
			report = *c.Report
		} else if failure == nil {
			report = parseChildReport([]byte(reply.Text))
			if report.Conclusion == "" {
				report.Conclusion = reply.Text
			}
		}
		reason := ""
		switch {
		case state == "Cancelled" || errors.Is(failure, context.Canceled):
			reason = childCancelReason(r, c)
		case failure != nil:
			if errors.Is(failure, context.DeadlineExceeded) {
				if deadline := taskDeadline(r, t); !deadline.IsZero() && !now().Before(deadline) {
					reason = "budget_exceeded"
				}
			}
			if reason == "" {
				reason = publicError(failure)
			}
		}
		if reason != "" && (failure != nil || state == "Cancelled") {
			report.Blockers = append(report.Blockers, reason)
		}
		for _, childID := range t.Children {
			child, err := get[childRow](tx, "instances", childID)
			if err != nil {
				return err
			}
			if child.State != "Succeeded" && !(child.Superseded && child.State == "Cancelled") {
				report.Blockers = append(report.Blockers, child.ID+" "+child.State)
			}
		}
		var verified []string
		for _, ref := range report.Artifacts {
			artifact, err := artifactByRef(tx, ref)
			if err != nil || !artifact.accessible(t) {
				report.Blockers = append(report.Blockers, "unavailable artifact reference")
				continue
			}
			verified = append(verified, ref)
		}
		report.Artifacts = verified
		if er = resolveQuestion(tx, &r, t.ID, ""); er != nil {
			return er
		}
		if r.ApprovalID != "" {
			if er = closeApprovals(tx, r.ID, t.ID); er != nil {
				return er
			}
			if er = refreshApproval(tx, &r); er != nil {
				return er
			}
		}
		if state == "Succeeded" && (len(report.Blockers) > 0 || report.Conclusion == "" || (len(t.Criteria) > 0 || c.Options.ReturnForm == "report") && len(report.Evidence) == 0) {
			state = "Partial"
		}
		c.Result = ChildResult{InstanceID: c.ID, TaskID: t.ID, Workspace: c.Workspace, BaseCommit: c.BaseCommit, State: state, Report: report, ConfigVersion: c.ProfileVersion, Consumed: t.Consumed, Reason: reason, Next: publicReasonNext(reason)}
		t.State, t.WaitReason = state, ""
		c.State = state
		t.Version++
		if er = put(tx, "instances", c.ID, c); er != nil {
			return er
		}
		if er = put(tx, "tasks", t.ID, t); er != nil {
			return er
		}
		if state == "Succeeded" && r.State == "Running" {
			if er = activateDependents(tx, &r, t.ID); er != nil {
				return er
			}
		}
		if er = tx.Delete("frames", t.ID); er != nil {
			return er
		}
		if er = endContextCompaction(tx, &r, t.ID, false); er != nil {
			return er
		}
		c.FinishedSeq = r.Cursor + 1
		if er = put(tx, "instances", c.ID, c); er != nil {
			return er
		}
		return emit(tx, &r, Event{Kind: "agent.finished", TaskID: t.ID, InstanceID: c.ID, Data: raw(c.Result)})
	})
	if err != nil && ctx.Err() == nil {
		e.failStore(err)
	}
}

func childCancelReason(r runRow, c childRow) string {
	// An interrupt from the parent or cleanup must never authorize a
	// follow-up. A user may stop a whole run or a single delegated task.
	if c.Superseded || c.CancelOrigin == "parent" || r.State == "CancelRequested" && !r.UserStopped {
		return "parent_stopped"
	}
	if c.CancelOrigin == "user" || r.State == "CancelRequested" && r.UserStopped {
		return "user_stopped"
	}
	return "parent_stopped"
}

func (e *Engine) failStore(err error) { e.cancel(fmt.Errorf("core: runtime persistence: %w", err)) }
