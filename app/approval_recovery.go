package app

import (
	"context"
	"errors"

	"github.com/superquail/quailharness/core"
)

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

// Only controlled categories and instructions can reach the main model.
// In particular, a failed review must never encourage replaying a command.
func reviewFailureGuidance(review ApprovalReview) (string, string) {
	reason := review.FailureReason
	if reason == "stale" && review.StaleReason != "" {
		reason = review.StaleReason
	}
	const skipped = "The tool did not run. "
	switch reason {
	case "instruction_changed":
		return reason, skipped + "Discard this proposal and follow the latest user instructions."
	case "target_changed", "workspace_changed":
		return reason, skipped + "Verify the current workspace and re-read the target before proposing a change."
	case "policy_changed", "task_authorization_changed", "approval_model_changed", "tool_changed":
		return reason, skipped + "Reassess the task under the current permissions and available tools."
	case "review_missing", "arguments_changed", "call_changed", "stale", "cancelled", "inactive":
		return reason, skipped + "Discard this proposal. Do not replay it."
	case "input_budget":
		return reason, skipped + "Reduce the size of the proposed operation without omitting required details."
	case "timeout", "invalid_output", "unavailable":
		return reason, skipped + "Report the review failure. Do not bypass review or repeat the call automatically."
	default:
		return "unavailable", skipped + "Report the review failure."
	}
}
