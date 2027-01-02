package app

import (
	"context"
	"errors"
	"slices"

	"github.com/superquail/quailharness/core"
)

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
	a.record = newApprovalReviewRecord(draft, uid())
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
	fresh.bindTarget(a.spawn, commandBinding{})
	record := a.record
	if record.Decision != "allow" || record.ApprovalBinding.change(fresh.ApprovalBinding) != "" {
		return errApprovalReviewFailed
	}
	at := now()
	record.ConsumedAt = &at
	return put(tx, "approval_reviews", record.ID, record)
}
