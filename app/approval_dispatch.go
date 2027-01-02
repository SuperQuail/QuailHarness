package app

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/core"
)

func approvalStateChange(t taskRow, r runRow) string {
	switch {
	case t.Cancel || r.State == "CancelRequested":
		return "cancelled"
	case t.State != "Running" || r.State != "Running":
		return "inactive"
	}
	return ""
}

// The host can offer a planned delegation even when the model itself has no
// tools. Its session permissions and the selected role are checked on spawn.
func (e *Engine) recheckApproval(tx Reader, t taskRow, c callRow, def core.ToolDef, review ApprovalReview, hostModel ReviewerSelection) (string, error) {
	if t.InstructionVersion != c.InstructionVersion {
		return "instruction_changed", nil
	}
	if !c.HostSpawn && (!hasRef(t.Tools, c.Call.Tool) || e.needsLoad(c.Call.Tool) && !hasRef(t.Loaded, c.Call.Tool)) {
		return "tool_changed", nil
	}
	fresh, err := e.approvalSnapshotFrom(tx, t, c.Call, def, hostModel, true)
	if err != nil {
		return "", err
	}
	if c.Call.Tool.Name == "job_output" && c.CommandBinding.JobGeneration != "" {
		generation, err := e.approvedJobGeneration(tx, t, c.Call, fresh.authorization)
		if err != nil {
			return "", err
		}
		if generation != c.CommandBinding.JobGeneration {
			return "target_changed", nil
		}
	}
	fresh.BindTarget(c.Call, c.CommandBinding)
	return review.ApprovalBinding.Change(fresh.ApprovalBinding), nil
}

// A retry repeats inference on an unexecuted proposal only. Recheck the
// authority after backoff before sending evidence to the same model again.
func (e *Engine) retryReviewCheck(ctx context.Context, snap approvalSnapshot, c callRow, def core.ToolDef) (string, error) {
	if e.cfg.Policy != nil || c.Call.Tool.Name == "exec_command" {
		task, err := read[taskRow](ctx, e, "tasks", snap.TaskID)
		if err != nil {
			return "", err
		}
		if reason := e.reviewedHostPolicy(ctx, task, snap.Mode, c); reason != "" {
			return reason, nil
		}
	}
	hostModel := e.approvalHostModel()
	var reason string
	err := e.store.View(ctx, func(r Reader) error {
		// A concurrent invocation can commit this key while the first
		// review backs off. The caller's mutate will reuse that receipt
		// or reject a conflicting key without creating a new call.
		if c.Result.CallID == "" && c.RequestRef != "" {
			if _, err := r.Get("requests", c.RequestRef); err == nil {
				reason = "call_changed"
				return nil
			} else if !errors.Is(err, core.ErrNotFound) {
				return err
			}
		}
		t, err := get[taskRow](r, "tasks", snap.TaskID)
		if err != nil {
			return err
		}
		run, err := get[runRow](r, "runs", snap.RunID)
		if err != nil {
			return err
		}
		if reason = approvalStateChange(t, run); reason != "" {
			return nil
		}
		if err := checkLease(r, t); err != nil {
			return err
		}
		reason, err = e.recheckApproval(r, t, c, def, ApprovalReview{ApprovalBinding: snap.ApprovalBinding}, hostModel)
		return err
	})
	return reason, err
}

// consumeApprovalReview validates the review and any human confirmation against
// the current snapshot once, in the dispatch transaction.
func (e *Engine) consumeApprovalReview(tx Transaction, c *callRow, task taskRow, def core.ToolDef, hostModel ReviewerSelection, inactive string) (bool, error) {
	review, err := get[ApprovalReview](tx, "approval_reviews", c.ReviewID)
	if err != nil {
		if !errors.Is(err, core.ErrNotFound) {
			return false, err
		}
		return e.staleApprovalReview(tx, c, ApprovalReview{}, "review_missing")
	}
	// An allow is single-use. A repeat rejection never rewrites the first
	// dispatch's settled state.
	if review.ConsumedAt != nil {
		return true, nil
	}
	if inactive != "" {
		return e.staleApprovalReview(tx, c, review, inactive)
	}
	reason, err := e.recheckApproval(tx, task, *c, def, review, hostModel)
	if err != nil {
		return false, err
	}
	if reason != "" {
		return e.staleApprovalReview(tx, c, review, reason)
	}
	// beginDispatch consumes the matching single-use grant in this same
	// transaction. Keep the original AI decision intact for the audit.
	authorized := review.Decision == "allow"
	if review.Decision == "ask" && task.requiresReview(review.Mode) {
		if c.Result.State != "Running" {
			return true, nil
		}
		if c.Result.ApprovalID == "" || c.GrantID != grantKey(c.Result.ApprovalID) {
			return false, core.ErrDenied
		}
		ap, err := get[approvalRow](tx, "approvals", c.Result.ApprovalID)
		if err != nil {
			return false, err
		}
		authorized = ap.Matches(review, c.Result.ApprovalID, task.Scope, effectTarget(*c))
	}
	valid := review.FailureReason == "" && review.SourcesDigest == c.SourcesDigest && authorized && review.ID == c.ReviewID &&
		review.CallID == c.Result.CallID && review.RunID == c.RunID && review.TaskID == c.TaskID &&
		review.Root == c.Root && review.Workspace == c.Workspace && review.Tool == c.Call.Tool &&
		review.PolicyID == c.PolicyID && review.PolicyRevision == c.PolicyRevision
	if !valid {
		return e.staleApprovalReview(tx, c, review, "call_changed")
	}
	at := now()
	review.ConsumedAt = &at
	if review.SourcesDigest != "" && !review.EvidenceIncomplete && review.Source != "fallback" {
		m, err := get[approval.Memory](tx, "approval_memory", task.ID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return false, err
		}
		m.Remember(review)
		if err = put(tx, "approval_memory", task.ID, m); err != nil {
			return false, err
		}
	}
	if err = put(tx, "approval_reviews", review.ID, review); err != nil {
		return false, err
	}
	return false, nil
}

func (e *Engine) staleApprovalReview(tx Transaction, c *callRow, review ApprovalReview, reason string) (bool, error) {
	review.MarkStale(reason)
	if review.ID != "" && review.ConsumedAt == nil {
		if err := put(tx, "approval_reviews", review.ID, review); err != nil {
			return false, err
		}
	}
	if c.Result.State != "Running" {
		return true, nil
	}
	if c.GrantID != "" {
		if _, err := revokeActionGrant(tx, c.GrantID, Option{}); err != nil {
			return false, err
		}
	}
	approval.ApplyOutcome(&c.Result, review)
	if err := e.settleTool(tx, c, "review"); err != nil {
		return false, err
	}
	run, err := get[runRow](tx, "runs", c.RunID)
	if err != nil {
		return false, err
	}
	if err := emit(tx, &run, Event{Kind: "tool.finished", TaskID: c.TaskID, Data: raw(c.Result.CallID)}); err != nil {
		return false, err
	}
	return true, nil
}

// Resolve owns the caller context. A concurrent stop must also reach the
// executor after dispatch, even if the worker has left its approval wait.
func (e *Engine) routeApproved(ctx context.Context, t taskRow, c callRow) (out json.RawMessage, err error) {
	ctx, stop := e.watchBudget(ctx, t, true)
	defer stop()
	defer func() {
		if recover() != nil {
			out, err = nil, core.ErrOutcomeUnknown
		}
	}()
	return e.route(ctx, t, c)
}

func endApprovalExecution(tx Transaction, t taskRow, callID string) error {
	if _, active := t.ApprovalExecutors[callID]; !active {
		return nil
	}
	delete(t.ApprovalExecutors, callID)
	return put(tx, "tasks", t.ID, t)
}

// Admission is sealed before joining. A background job is independent as
// soon as its launch receipt commits. Never await its process exit here.
func (e *Engine) waitApprovalExecutors(ctx context.Context, t taskRow) error {
	_, err := waitUntil(ctx, e, func() (struct{}, bool, error) {
		current, err := read[taskRow](ctx, e, "tasks", t.ID)
		if err != nil || len(current.ApprovalExecutors) == 0 {
			return struct{}{}, true, err
		}
		for callID, owner := range current.ApprovalExecutors {
			if e.owner == nil || owner == e.owner.ID {
				continue
			}
			alive, err := e.owner.Alive(owner)
			if err != nil {
				return struct{}{}, false, err
			}
			if !alive {
				if err := e.loseApprovalReceipt(ctx, current, callID, owner); err != nil {
					return struct{}{}, false, err
				}
			}
		}
		return struct{}{}, false, nil
	})
	return err
}

// An approving process can disappear while the run owner remains alive.
// Recheck after probing the lease so a late real receipt always wins.
func (e *Engine) loseApprovalReceipt(ctx context.Context, t taskRow, callID, owner string) error {
	return e.update(ctx, func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", t.ID)
		if err != nil {
			return err
		}
		if current, active := task.ApprovalExecutors[callID]; !active || current != owner {
			return nil
		}
		c, err := get[callRow](tx, "tool_calls", callID)
		if err != nil {
			return err
		}
		if c.TaskID != t.ID || c.RunID != t.RunID || c.Result.CallID != callID || c.GrantID == "" || c.Result.State != "Running" {
			return core.ErrConflict
		}
		if err = recordLostToolReceipt(tx, &c); err != nil {
			return err
		}
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return err
		}
		return emit(tx, &r, Event{Kind: "tool.finished", TaskID: t.ID, InstanceID: t.InstanceID, Data: raw(callID)})
	})
}
