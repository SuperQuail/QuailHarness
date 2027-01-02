package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/core"
)

type ApprovalBinding = approval.ApprovalBinding
type ApprovalReview = approval.ApprovalReview

const (
	ReviewDeniedCode = approval.ReviewDeniedCode
	ReviewFailedCode = approval.ReviewFailedCode
)

var (
	approvalReviewDeadline      = 90 * time.Second
	approvalReviewBackoff       = []time.Duration{200 * time.Millisecond, 400 * time.Millisecond}
	approvalReviewSleep         = approval.Wait
	approvalReviewAfterDecision func()
	approvalReviewAfterRecord   func()
)

var (
	errApprovalReviewInputBudget = approval.ErrInputBudget
	errApprovalReviewFailed      = fmt.Errorf("%w: AI approval review failed", core.ErrDenied)
)

// The tool, host delegation and post-confirmation paths share an immutable
// proposal, retry budget and cancellation audit.
func (e *Engine) reviewProposal(ctx context.Context, t taskRow, c callRow, def core.ToolDef, authorized toolAuthorization) (approval.Draft, error) {
	snap, err := e.snapshotForReview(ctx, t, c.Call, def, c.CommandBinding.rule(c.Call.Tool.Name))
	if err != nil && !errors.Is(err, errApprovalReviewInputBudget) {
		return approval.Draft{}, err
	}
	// The host policy and target probes ran outside the store. Never send
	// this proposal to the reviewer under a different authorization.
	if authorized != snap.authorization || c.InstructionVersion != snap.InstructionVersion || staleInstruction(ctx, t) {
		return approval.Draft{}, core.ErrDenied
	}
	if err == nil && c.Call.Tool.Name == "exec_command" && !c.CommandBinding.rule(c.Call.Tool.Name) {
		snap.BindTarget(c.Call, c.CommandBinding)
		sources := e.approvalSources(ctx, t, c.Call, snap.Mode)
		snap.SourcesDigest = sources.Digest
		snap.EvidenceIncomplete = sources.Incomplete
		c.SourcesDigest = sources.Digest
		var previous *approval.Precedent
		if sources.Digest != "" && !sources.Incomplete {
			memory, loadErr := read[approval.Memory](ctx, e, "approval_memory", t.ID)
			if loadErr != nil && !errors.Is(loadErr, core.ErrNotFound) {
				return approval.Draft{}, loadErr
			}
			previous = memory.Find(snap.ApprovalBinding, sources.Digest)
		}
		if !snap.Enrich(sources, previous) {
			snap.EvidenceIncomplete = true
		}
	}
	return e.reviewSnapshot(ctx, snap, c, def, err)
}

// Inference runs outside the store for both active calls and new delegations
// requested against a stopped task. Only a validated snapshot may be used.
func (e *Engine) reviewSnapshot(ctx context.Context, snap approvalSnapshot, c callRow, def core.ToolDef, err error) (approval.Draft, error) {
	if err != nil && !errors.Is(err, errApprovalReviewInputBudget) {
		return approval.Draft{}, err
	}
	snap.BindTarget(c.Call, c.CommandBinding)
	reviewer := approval.Reviewer{
		Deadline: approvalReviewDeadline, Backoff: approvalReviewBackoff, Sleep: approvalReviewSleep,
		Recheck: func(ctx context.Context) (string, error) { return e.retryReviewCheck(ctx, snap, c, def) },
	}
	draft, err := reviewer.Decide(ctx, snap.Proposal, c.Call, c.CommandBinding.rule(c.Call.Tool.Name), err, e.resolveReviewer)
	if err != nil {
		e.recordCancelledApprovalReview(ctx, draft, c.Result.CallID)
	}
	return draft, err
}

// recordCancelledApprovalReview keeps an audit record for a review whose
// caller cancelled. It never converts the cancellation into tool feedback.
func (e *Engine) recordCancelledApprovalReview(ctx context.Context, draft approval.Draft, callID string) {
	if callID == "" {
		callID = uid()
	}
	record := draft.Record(uid(), callID)
	record.FailureReason = "cancelled"
	_ = e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		return put(tx, "approval_reviews", record.ID, record)
	})
}

// Preserve a failed audit if a state transition prevented the transaction
// that would have created the call from committing.
func (e *Engine) recordInactiveApproval(ctx context.Context, rv ApprovalReview, reason string) {
	rv.Decision = ""
	rv.MarkStale(reason)
	_ = e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		return put(tx, "approval_reviews", rv.ID, rv)
	})
}

// reviewCall is Tools.Call's reviewer gate for an AutoApprove decision. The
// review happens before the call row exists; the row and its audit record are
// committed together only after the evidence is re-validated.
func (s toolsService) reviewCall(ctx context.Context, t taskRow, call core.ToolCall, check toolCheck, opts ...Option) (core.ToolResult, error) {
	request, err := options(opts)
	if err != nil {
		return core.ToolResult{}, err
	}
	if callID, ok, err := s.lookupToolCall(ctx, t.ID, call, request); err != nil {
		return core.ToolResult{}, err
	} else if ok {
		return s.Result(ctx, callID)
	}
	def, err := s.toolDefinition(ctx, t, call.Tool)
	if err != nil {
		return core.ToolResult{}, err
	}
	draft, err := s.reviewProposal(ctx, t, callRow{
		Call: call, CommandBinding: check.binding, InstructionVersion: t.InstructionVersion, RequestRef: request.key,
	}, def, check.authorization)
	if err != nil {
		return core.ToolResult{}, err
	}
	if approvalReviewAfterDecision != nil {
		approvalReviewAfterDecision()
	}

	callID := uid()
	record := draft.Record(uid(), callID)
	hostModel := s.approvalHostModel()
	var start, created bool
	var stateLost string
	cid, err := mutate(ctx, s.Engine, "tool.call", []any{t.ID, call}, opts, func(tx Transaction, o Option) (string, error) {
		created = true
		run, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return "", err
		}
		current, err := get[taskRow](tx, "tasks", t.ID)
		if err != nil {
			return "", err
		}
		if stateLost = approvalStateChange(current, run); stateLost != "" {
			return "", core.ErrDenied
		}
		if call.Tool.Name == "agent_spawn" && (current.Depth >= s.cfg.MaxDepth || current.InstanceID == "" && len(run.Plans) > 0) ||
			isChildTool(call.Tool.Name) && current.InstanceID == "" {
			return "", core.ErrDenied
		}
		if err = checkLease(tx, current); err != nil {
			return "", err
		}
		row := callRow{
			InstructionVersion: t.InstructionVersion,
			ParallelGroup:      parallelGroup(ctx, call), CommandBinding: check.binding, Workspace: current.Workspace, TaskID: t.ID, RunID: run.ID, Call: call, Root: current.root(s.cfg.Root),
			Result:   core.ToolResult{CallID: callID, ActionID: callID, State: "Running"},
			ReviewID: record.ID, SourcesDigest: record.SourcesDigest,
		}
		if record.FailureReason == "" {
			reason, err := s.recheckApproval(tx, current, row, def, record, hostModel)
			if err != nil {
				return "", err
			}
			if staleInstruction(ctx, current) {
				reason = "instruction_changed"
			}
			if reason != "" {
				record.MarkStale(reason)
			}
		}
		row.PolicyID, row.PolicyRevision, err = scopePolicy(tx, current.Scope)
		if err != nil {
			return "", err
		}
		row.Effect = effectful(call)
		if f, frameErr := get[executionFrame](tx, "frames", t.ID); frameErr == nil && f.Pending != nil {
			for i, proposed := range f.Pending.Calls {
				if o.key == f.TurnID+"/"+proposed.CallID && proposed.Tool == call.Tool {
					row.ModelCallID, row.TurnID, row.Ordinal = proposed.CallID, f.TurnID, i+1
					break
				}
			}
		} else if frameErr != nil && !errors.Is(frameErr, core.ErrNotFound) {
			return "", frameErr
		}
		if row.TurnID == "" {
			row.RequestRef = o.key
		}
		if current.requiresReview(record.Mode) && record.Decision == "ask" && record.FailureReason == "" {
			return callID, requestReviewConfirmation(tx, &run, current, &row, record)
		}
		start = approval.ApplyOutcome(&row.Result, record)
		prepareEffect(&row)
		if err = put(tx, "tool_calls", row.Result.CallID, row); err != nil {
			return "", err
		}
		if err = put(tx, "approval_reviews", record.ID, record); err != nil {
			return "", err
		}
		return row.Result.CallID, emit(tx, &run, Event{Kind: "tool." + strings.ToLower(row.Result.State), TaskID: t.ID, InstanceID: current.InstanceID, Data: raw(row.Result.CallID)})
	})
	if err != nil {
		if stateLost != "" {
			s.recordInactiveApproval(ctx, record, stateLost)
		}
		return core.ToolResult{}, err
	}
	if !created {
		return s.Result(ctx, cid)
	}
	if start {
		if approvalReviewAfterRecord != nil {
			approvalReviewAfterRecord()
		}
		return s.invoke(ctx, cid, false)
	}
	return s.Result(ctx, cid)
}

func (e *Engine) callResult(ctx context.Context, id string) (core.ToolResult, error) {
	row, err := read[callRow](ctx, e, "tool_calls", id)
	if err != nil {
		return core.ToolResult{}, err
	}
	e.observeApproval(e.ctx, row.Result)
	return row.Result, nil
}

// reviewApprovedCall reviews a call after the host gate. On denial or review
// failure, invoke reads the persisted pending or failed result and stops.
func (e *Engine) reviewApprovedCall(ctx context.Context, row *callRow, t taskRow, authorized toolAuthorization) error {
	def, err := e.toolDefinition(ctx, t, row.Call.Tool)
	if err != nil {
		return err
	}
	draft, err := e.reviewProposal(ctx, t, *row, def, authorized)
	if err != nil {
		return err
	}
	if approvalReviewAfterDecision != nil {
		approvalReviewAfterDecision()
	}

	record := draft.Record(uid(), row.Result.CallID)
	hostModel := e.approvalHostModel()
	var stateLost string
	failed := false
	err = e.update(ctx, func(tx Transaction) error {
		currentTask, err := get[taskRow](tx, "tasks", row.TaskID)
		if err != nil {
			return err
		}
		run, err := get[runRow](tx, "runs", row.RunID)
		if err != nil {
			return err
		}
		if stateLost = approvalStateChange(currentTask, run); stateLost != "" {
			return core.ErrDenied
		}
		current, err := get[callRow](tx, "tool_calls", row.Result.CallID)
		if err != nil {
			return err
		}
		current.SourcesDigest = record.SourcesDigest
		if current.ReviewID != "" || current.Result.State != "Running" {
			return core.ErrConflict
		}
		if record.FailureReason == "" {
			reason, err := e.recheckApproval(tx, currentTask, current, def, record, hostModel)
			if err != nil {
				return err
			}
			if reason != "" {
				record.MarkStale(reason)
			}
		}
		if currentTask.requiresReview(record.Mode) && record.Decision == "ask" && record.FailureReason == "" {
			// invoke must return the persisted Pending result without dispatch.
			failed = true
			return requestReviewConfirmation(tx, &run, currentTask, &current, record)
		}
		current.ReviewID = record.ID
		if !approval.ApplyOutcome(&current.Result, record) {
			failed = true
			if current.GrantID != "" {
				if _, err = revokeActionGrant(tx, current.GrantID, Option{}); err != nil {
					return err
				}
			}
			if err = put(tx, "approval_reviews", record.ID, record); err != nil {
				return err
			}
			if err = e.settleTool(tx, &current, "review"); err != nil {
				return err
			}
			return emit(tx, &run, Event{Kind: "tool.finished", TaskID: current.TaskID, InstanceID: t.InstanceID, Data: raw(current.Result.CallID)})
		}
		if err = put(tx, "tool_calls", current.Result.CallID, current); err != nil {
			return err
		}
		return put(tx, "approval_reviews", record.ID, record)
	})
	if err != nil {
		if stateLost != "" {
			e.recordInactiveApproval(ctx, record, stateLost)
		}
		return err
	}
	if failed {
		return errApprovalReviewFailed
	}
	row.ReviewID, row.SourcesDigest = record.ID, record.SourcesDigest
	return nil
}
