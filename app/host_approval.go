package app

import (
	"context"
	"fmt"

	"github.com/superquail/quailharness/core"
)

// Host delegations include options that the model-facing agent_spawn schema
// cannot express. Resume the original caller with those options after Resolve.
func (a agentsService) requestHostSpawn(ctx context.Context, t taskRow, name string, in SpawnOptions, planned bool, pending *approvalHostReview, opts ...Option) (Child, error) {
	rv := pending.Review
	row := callRow{
		InstructionVersion: t.InstructionVersion,
		HostSpawn:          true, TaskID: t.ID, RunID: t.RunID, Workspace: t.Workspace, Root: rv.Root,
		PolicyID: rv.PolicyID, PolicyRevision: rv.PolicyRevision, Call: pending.Call,
		Result: core.ToolResult{CallID: rv.CallID, ActionID: rv.CallID},
	}
	hostModel := a.approvalHostModel()
	err := a.update(ctx, func(tx Transaction) error {
		current, err := get[taskRow](tx, "tasks", t.ID)
		if err != nil {
			return err
		}
		run, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return err
		}
		reason := approvalStateChange(current, run)
		if reason == "" && staleInstruction(ctx, current) {
			reason = "instruction_changed"
		}
		if reason == "" {
			reason, err = a.recheckApproval(tx, current, row, pending.Def, rv, hostModel)
			if err != nil {
				return err
			}
		}
		if reason != "" {
			rv.markStale(reason)
			return put(tx, "approval_reviews", rv.ID, rv)
		}
		return requestReviewConfirmation(tx, &run, current, &row, rv)
	})
	if err != nil {
		return Child{}, err
	}
	if rv.FailureReason != "" {
		return Child{}, errApprovalReviewFailed
	}
	// Never leave an actionable request behind if this caller disappears.
	defer func() {
		_ = a.update(context.WithoutCancel(ctx), func(tx Transaction) error {
			return cancelHostSpawn(tx, row.Result.CallID)
		})
	}()
	ap, err := a.Approvals().Get(ctx, row.Result.ApprovalID)
	if err != nil {
		return Child{}, err
	}
	a.watchApproval(ap)
	wait := ctx
	result, err := waitUntil(wait, a.Engine, func() (core.ToolResult, bool, error) {
		r, err := a.callResult(wait, rv.CallID)
		return r, r.State != "Pending", err
	})
	if err != nil {
		return Child{}, err
	}
	if result.State != "Running" {
		return Child{}, fmt.Errorf("%w: host delegation declined after approval review", core.ErrDenied)
	}
	decision, err := t.authorize(ctx, t.toolContext(a.cfg.Root, rv.Mode, pending.Call, ""), a.cfg.Runner, a.cfg.Policy)
	if err != nil {
		return Child{}, err
	}
	if decision.Verdict != core.VerdictReview {
		return Child{}, core.ErrDenied
	}
	return a.spawnWithReview(ctx, t.ID, name, in, planned, pending, opts...)
}

// Called inside the child creation transaction. A failed spawn rolls back both
// consumption and the success receipt, so no uncommitted child is reported.
func consumeHostSpawnGrant(tx Transaction, t taskRow, rv ApprovalReview) error {
	c, err := get[callRow](tx, "tool_calls", rv.CallID)
	if err != nil {
		return err
	}
	ap, err := get[approvalRow](tx, "approvals", c.Result.ApprovalID)
	if err != nil {
		return err
	}
	if !c.HostSpawn || c.Result.State != "Running" || c.Result.CallID != rv.CallID || c.ReviewID != rv.ID ||
		!t.requiresReview(rv.Mode) || c.Call.Tool != rv.Tool || digest(c.Call.Args) != rv.ArgsDigest || c.Root != rv.Root ||
		ap.State != "Approved" || ap.ID != c.Result.ApprovalID || ap.ReviewID != rv.ID || ap.CallID != rv.CallID ||
		ap.TaskID != t.ID || ap.RunID != t.RunID || ap.Scope != t.Scope || ap.TargetHash != effectTarget(c) ||
		c.GrantID != grantKey(ap.ID) {
		return core.ErrDenied
	}
	if err = consumeGrant(tx, c); err != nil {
		return err
	}
	c.Result.State = "Succeeded"
	return put(tx, "tool_calls", rv.CallID, c)
}

func cancelHostSpawn(tx Transaction, id string) error {
	c, err := get[callRow](tx, "tool_calls", id)
	if err != nil || !c.HostSpawn || c.Result.State != "Pending" && c.Result.State != "Running" {
		return err
	}
	if c.Result.State == "Pending" {
		ap, err := get[approvalRow](tx, "approvals", c.Result.ApprovalID)
		if err != nil {
			return err
		}
		ap.State, ap.ResolvedAt, ap.Version = "Cancelled", now(), ap.Version+1
		if err = put(tx, "approvals", ap.ID, ap); err != nil {
			return err
		}
		run, err := get[runRow](tx, "runs", c.RunID)
		if err != nil {
			return err
		}
		if err = refreshApproval(tx, &run); err != nil {
			return err
		}
		run.Version++
		if err = emit(tx, &run, Event{Kind: "approval.resolved", ApprovalID: ap.ID, TaskID: c.TaskID}); err != nil {
			return err
		}
	}
	c.Result.State = "Cancelled"
	if err = recordEffectResult(tx, &c, "host"); err != nil {
		return err
	}
	return put(tx, "tool_calls", id, c)
}
