package app

import (
	"context"
	"errors"
	"slices"

	"github.com/superquail/quailharness/core"
)

// RunModelOptions carries the trusted host's pinned selection. Tools describes
// the target model's capability. It cannot add or remove any authorized tool.
type RunModelOptions struct {
	RunID, ModelID, ReasoningEffort string
	Tools                           bool
}

// RunModelReceipt returns both control versions from the same commit.
type RunModelReceipt struct {
	RunID                      string
	SessionVersion, RunVersion int64
}

func (s *Session) modelRun(r Reader, row sessionRow, id string) (runRow, taskRow, error) {
	var t taskRow
	if row.Busy != id {
		return runRow{}, t, core.ErrConflict
	}
	run, err := get[runRow](r, "runs", id)
	if err != nil {
		return run, t, err
	}
	if run.ID != id || run.SessionID != row.ID || run.TaskID == "" || run.State != "Running" {
		return run, t, core.ErrConflict
	}
	t, err = get[taskRow](r, "tasks", run.TaskID)
	if err != nil {
		return run, t, err
	}
	if t.ID != run.TaskID || t.RunID != id || t.SessionID != row.ID || t.Scope != row.Scope ||
		t.Role != "main" || t.ParentID != "" || t.InstanceID != "" || t.Cancel || t.State != "Running" ||
		t.ModelID != run.ModelID || t.ModelID != row.ModelID || t.ReasoningEffort != row.ReasoningEffort {
		return run, t, core.ErrConflict
	}
	mode, err := scopedMode(r, row.Scope, limitMode(s.e.cfg.Mode, row.AccessMode))
	if err == nil && mode != s.AccessMode {
		err = core.ErrConflict
	}
	return run, t, err
}

// Only a model call or an uncommitted final answer can be superseded here.
// An accepted tool plan (including its turn ID and receipts) stays intact.
// Persist the marker so a later switch cannot revive a discarded final answer.
type turnModelChange struct {
	Discard bool
	Owner   string
}

// A running request may finish normally. Its adapter can issue a private
// continuation only when the reply arrives, after the switch has committed.
// Such a proposal has not executed yet and can be retired as a whole.
func (c *turnModelChange) retireReply(protocol *core.ProtocolState, failure error) bool {
	if c == nil || errors.Is(failure, errUnknown) || errors.Is(failure, core.ErrOutcomeUnknown) {
		return false
	}
	return c.Discard || failure != nil || protocol != nil && (c.Owner == "" || protocol.Owner != c.Owner)
}

func markModelChange(tx Transaction, r *runRow, t taskRow, f executionFrame, model, effort, owner string) error {
	if !f.InFlight && f.Final == nil || t.ModelID == model && t.ReasoningEffort == effort {
		return nil
	}
	if f.ModelChange != nil && f.ModelChange.Discard {
		return nil
	}
	f.ModelChange = &turnModelChange{Discard: f.Final != nil, Owner: owner}
	if f.ModelChange.Discard {
		if err := emit(tx, r, Event{Kind: "model.superseded", TaskID: t.ID, TurnID: f.TurnID}); err != nil {
			return err
		}
	}
	return put(tx, "frames", t.ID, &f)
}

func modelChangeAt(r Reader, id, turn string) (*turnModelChange, error) {
	f, err := get[struct {
		TurnID      string
		ModelChange *turnModelChange
	}](r, "frames", id)
	if err == nil && f.TurnID != turn {
		return nil, core.ErrConflict
	}
	return f.ModelChange, err
}

func modelInputHasImage(m core.Message) bool {
	return slices.ContainsFunc(m.Parts, func(p core.Part) bool { return p.Kind == "image" })
}

// Before the worker saves its first frame, an earlier turn may still supply
// images. Read that prefix outside the write transaction. Once the frame is
// present it is authoritative, including any installed compaction.
func (s *Session) checkModelHistory(ctx context.Context, id string) error {
	var initial *sessionRow
	err := s.e.store.View(ctx, func(r Reader) error {
		row, err := s.e.executableSession(r, s.ID)
		if err != nil || row.Seq == 0 || row.Busy != id || row.Scope != s.Scope || !row.InternalHistory {
			return err
		}
		run, _, err := s.modelRun(r, row, id)
		if err != nil {
			return err
		}
		if _, err = r.Get("frames", run.TaskID); errors.Is(err, core.ErrNotFound) {
			initial = &row
			return nil
		}
		return err
	})
	if err != nil || initial == nil {
		return err
	}
	history, err := s.e.contextHistory(ctx, *initial)
	if err == nil && slices.ContainsFunc(history, modelInputHasImage) {
		return ErrModelVision
	}
	return err
}

// SetRunModel uses Expect(sessionVersion). The run ID is mandatory, even if
// the session happens to have exactly one active run. A stale request must
// never become an idle option change or follow a subsequent send.
func (s *Session) SetRunModel(ctx context.Context, c RunModelOptions, opts ...Option) (RunModelReceipt, error) {
	if s.e.cfg.SessionPolicy != nil {
		return RunModelReceipt{}, core.ErrDenied
	}
	return s.setRunModel(ctx, c, SessionSelection{}, opts...)
}

func (s *Session) setRunModel(ctx context.Context, c RunModelOptions, selection SessionSelection, opts ...Option) (RunModelReceipt, error) {
	var zero RunModelReceipt
	if s.HistoryOnly {
		return zero, ErrHistoryOnly
	}
	if _, remote := s.e.cfg.Runner.(fixedRunner); remote || ctx.Value(childIdentity{}) != nil {
		return zero, core.ErrDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Scope == "" || c.RunID == "" || c.ModelID == "" {
		return zero, core.ErrInvalid
	}
	next, err := s.e.resolveModel(ctx, c.ModelID)
	if err != nil {
		return zero, err
	}
	if !supportsEffort(next, c.ReasoningEffort) {
		return zero, ErrModelEffort
	}
	owner := protocolOwner(next)
	capacity := contextCapacity(next, c.ModelID, s.e.cfg.ContextWindow)
	tools := ModelAllowsTools(next, c.Tools)
	v, ok := next.(interface{ SupportsVision() bool })
	vision := ok && v.SupportsVision()
	if !vision {
		if err := s.checkModelHistory(ctx, c.RunID); err != nil {
			return zero, err
		}
	}
	rec, err := mutateSession(ctx, s.e, selection.Guard, "session.run_model", []any{s.ID, s.Scope, c}, opts, func(tx Transaction, o Option) (RunModelReceipt, error) {
		row, err := s.optionsSession(tx, o)
		if err != nil {
			return zero, err
		}
		run, task, err := s.modelRun(tx, row, c.RunID)
		if err != nil {
			return zero, err
		}
		frame, err := modelSwitchFrame(tx, task, owner)
		if err != nil {
			return zero, err
		}
		if !tools && (len(row.Main) != 0 || len(task.Tools) != 0 || frame.Pending != nil) {
			return zero, ErrModelTools
		}
		if !vision && (modelInputHasImage(run.Input) || slices.ContainsFunc(frame.Messages, modelInputHasImage) || slices.ContainsFunc(task.Inbox, modelInputHasImage)) {
			return zero, ErrModelVision
		}
		if err = markModelChange(tx, &run, task, frame, c.ModelID, c.ReasoningEffort, owner); err != nil {
			return zero, err
		}
		if row.ModelID != c.ModelID {
			row.ContextAnchor = nil
		}
		row.ModelID, row.ReasoningEffort = c.ModelID, c.ReasoningEffort
		row.Version++
		if err = put(tx, "sessions", row.ID, row); err != nil {
			return zero, err
		}
		req := ModelSwitch{RunID: run.ID, ModelID: c.ModelID, Reason: "session.options"}
		if err = applyModelSwitch(tx, &run, task, req, c.ReasoningEffort, capacity); err != nil {
			return zero, err
		}
		return RunModelReceipt{RunID: run.ID, SessionVersion: row.Version, RunVersion: run.Version}, nil
	})
	if err == nil && rec.SessionVersion > s.Version {
		if s.ModelID != c.ModelID {
			s.ContextTokens = 0
		}
		s.ModelID, s.ReasoningEffort, s.Version = c.ModelID, c.ReasoningEffort, rec.SessionVersion
	}
	return rec, err
}
