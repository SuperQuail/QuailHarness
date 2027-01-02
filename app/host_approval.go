package app

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/superquail/quailharness/core"
)

// The spawn transaction consumes the review and any matching human grant.
type approvalHostReview struct {
	Review ApprovalReview
	Call   core.ToolCall
	Def    core.ToolDef
}

// approvalHostSpawnCall builds the synthetic agent_spawn call used by the
// host-initiated path. Its arguments carry every effective SpawnOptions field
// so the reviewer evidence (and its digest) covers the real delegation.
func approvalHostSpawnCall(roleName string, in SpawnOptions) core.ToolCall {
	def, _ := BuiltinTool("agent_spawn")
	return core.ToolCall{Tool: def.Ref, Args: raw(map[string]any{
		"role": roleName, "task": in.Task, "artifact_refs": in.ArtifactRefs, "files": in.Files,
		"workspace": in.Workspace, "profile_id": in.ProfileID, "model_id": in.ModelID,
		"isolation": in.Isolation, "return_form": in.ReturnForm,
		"criteria": in.Criteria, "constraints": in.Constraints, "deliverables": in.Deliverables,
		"max_steps": in.MaxSteps, "budget": in.Budget,
	})}
}

// Host and planned delegations use the same reviewer. Only ask creates a
// pending confirmation. Child creation checks and consumes the decision.
func (a agentsService) reviewHostSpawn(ctx context.Context, t taskRow, call core.ToolCall, def core.ToolDef, authorized toolAuthorization) (*approvalHostReview, error) {
	draft, err := a.reviewProposal(ctx, t, callRow{
		Call: call, HostSpawn: true, InstructionVersion: t.InstructionVersion,
	}, def, authorized)
	if err != nil {
		return nil, err
	}
	if approvalReviewAfterDecision != nil {
		approvalReviewAfterDecision()
	}
	record := draft.Record(uid(), uid())
	if t.requiresReview(record.Mode) && record.Decision == "ask" && record.FailureReason == "" {
		return &approvalHostReview{Review: record, Call: call, Def: def}, nil
	}
	if err = a.update(ctx, func(tx Transaction) error { return put(tx, "approval_reviews", record.ID, record) }); err != nil {
		return nil, err
	}
	if record.Decision == "deny" && record.FailureReason == "" {
		return nil, fmt.Errorf("%w: delegation denied by approval review", core.ErrDenied)
	}
	if record.FailureReason != "" || record.Decision != "allow" {
		return nil, fmt.Errorf("%w: AI approval review failed: %s", core.ErrDenied, record.FailureReason)
	}
	if approvalReviewAfterRecord != nil {
		approvalReviewAfterRecord()
	}
	return &approvalHostReview{Review: record, Call: call, Def: def}, nil
}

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
			rv.MarkStale(reason)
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
		!ap.Matches(rv, c.Result.ApprovalID, t.Scope, effectTarget(c)) ||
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

// One explicit message starts one delegation. Neither controller call is
// dispatched to the old task, whose approvals and grants remain closed.
type followupApproval struct {
	hostModel   ReviewerSelection
	send, spawn core.ToolCall
	snapshot    approvalSnapshot
	inputErr    error
	record      ApprovalReview
}

func (a *followupApproval) prepare(tx Reader, e *Engine, t taskRow, options SpawnOptions, text string) error {
	send, _ := BuiltinTool("agent_send")
	a.send = core.ToolCall{Tool: send.Ref, Args: raw(map[string]string{"instance_id": t.InstanceID, "text": text})}
	a.spawn = approvalHostSpawnCall(t.Role, options)
	if !t.requiresReview(t.Mode) {
		return nil
	}
	a.snapshot, a.inputErr = a.evidence(tx, e, t, text, false)
	if errors.Is(a.inputErr, errApprovalReviewInputBudget) {
		return nil // Record the failed review without sending oversized input.
	}
	return a.inputErr
}

func (a *followupApproval) evidence(tx Reader, e *Engine, t taskRow, text string, bindingOnly bool) (approvalSnapshot, error) {
	// Use the same verified user input shape as a direct append. Replace the
	// old inbox on this local copy so no pending message authorizes new work.
	t.Inbox = []core.Message{{Role: "user", Text: text}}
	def, _ := BuiltinTool("agent_spawn")
	return e.approvalSnapshotFrom(tx, t, a.spawn, def, a.hostModel, bindingOnly)
}

func (a *followupApproval) checkPolicy(ctx context.Context, e *Engine, t taskRow) error {
	expected := "allow"
	if t.requiresReview(t.Mode) {
		expected = core.VerdictReview
	}
	for _, call := range []core.ToolCall{a.send, a.spawn} {
		call.Args = slices.Clone(call.Args)
		decision, err := t.authorize(ctx, t.toolContext(e.cfg.Root, t.Mode, call, ""), e.cfg.Runner, e.cfg.Policy)
		if err != nil {
			return err
		}
		if decision.Verdict != expected {
			return core.ErrDenied
		}
	}
	return nil
}

func (a *followupApproval) authorize(ctx context.Context, e *Engine, t taskRow) error {
	if err := a.checkPolicy(ctx, e, t); err != nil || !t.requiresReview(t.Mode) {
		return err
	}
	def, _ := BuiltinTool("agent_spawn")
	draft, err := e.reviewSnapshot(ctx, a.snapshot, callRow{Call: a.spawn, HostSpawn: true}, def, a.inputErr)
	if err != nil {
		return err
	}
	a.record = draft.Record(uid(), uid())
	// A stopped task cannot own a pending confirmation. Only an independent
	// allow can be consumed, in the transaction that creates its successor.
	if a.record.FailureReason != "" || a.record.Decision != "allow" {
		if err = e.update(ctx, func(tx Transaction) error {
			return put(tx, "approval_reviews", a.record.ID, a.record)
		}); err != nil {
			return err
		}
		if a.record.FailureReason != "" {
			return errApprovalReviewFailed
		}
		if a.record.Decision == "ask" {
			return core.ErrReviewRequired
		}
		return core.ErrDenied
	}
	if err := a.checkPolicy(ctx, e, t); err != nil {
		e.recordInactiveApproval(ctx, a.record, "policy_changed")
		return err
	}
	a.hostModel = e.approvalHostModel()
	return nil
}

func (a *followupApproval) consume(tx Transaction, e *Engine, t taskRow, text string) error {
	if !t.requiresReview(t.Mode) {
		return nil
	}
	fresh, err := a.evidence(tx, e, t, text, true)
	if err != nil {
		return err
	}
	fresh.BindTarget(a.spawn, commandBinding{})
	record := a.record
	if record.Decision != "allow" || record.ApprovalBinding.Change(fresh.ApprovalBinding) != "" {
		return errApprovalReviewFailed
	}
	at := now()
	record.ConsumedAt = &at
	return put(tx, "approval_reviews", record.ID, record)
}
