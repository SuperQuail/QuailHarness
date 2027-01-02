// Package approval evaluates one proposed tool invocation. The App owns
// transactions, host policy, model selection and the final dispatch.
package approval

import (
	"encoding/json"
	"time"

	"github.com/superquail/quailharness/core"
)

// Review failure codes are stable tool-feedback categories. They are never
// provider error text.
const (
	ReviewDeniedCode = "AUTO_REVIEW_DENIED"
	ReviewFailedCode = "AUTO_REVIEW_FAILED"
)

// ApprovalReview is the durable audit record for one independent review of
// one tool call. It stores digests, the validated verdict and usage only; raw
// prompts, arguments, tool output and credentials are never persisted here.
type ApprovalReview struct {
	ApprovalBinding
	ID                 string
	CallID             string
	TaskVersion        int64
	SessionVersion     int64
	PromptDigest       string
	EvidenceDigest     string
	SourcesDigest      string
	EvidenceIncomplete bool
	Decision           string
	Risk               string
	Reason             string
	Attempts           int
	Inspections        int
	Source             string
	Category           string
	ReasonCode         string
	FailureReason      string
	StaleReason        string
	StartedAt          time.Time
	CompletedAt        time.Time
	ConsumedAt         *time.Time
	Usage              core.Usage
}

type Outcome struct {
	Decision      string
	Risk          string
	Reason        string
	Attempts      int
	Inspections   int
	Source        string
	Category      string
	ReasonCode    string
	FailureReason string
	StaleReason   string
	Usage         core.Usage
	StartedAt     time.Time
	CompletedAt   time.Time
}

func (rv *ApprovalReview) MarkStale(reason string) {
	rv.FailureReason, rv.StaleReason = "stale", reason
}

// Only controlled categories and instructions can reach the main model.
// In particular, a failed review must never encourage replaying a command.
func FailureGuidance(review ApprovalReview) (string, string) {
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

func approvalReviewDeniedData(risk, reason string) json.RawMessage {
	return raw(map[string]string{"error": ReviewDeniedCode, "risk": risk, "reason": reason})
}

// ApplyOutcome records a terminal failure or prepares one allow.
// Only an explicit ask may enter the separate confirmation path.
func ApplyOutcome(result *core.ToolResult, review ApprovalReview) bool {
	if review.FailureReason != "" || review.Decision == "" {
		reason, next := FailureGuidance(review)
		result.State = "Denied"
		result.Failure = &core.Failure{Code: ReviewFailedCode, Reason: reason, Next: next}
		result.Data = raw(map[string]string{"error": ReviewFailedCode, "reason": reason, "next": next})
		return false
	}
	if review.Decision == "allow" {
		result.State = "Running"
		return true
	}
	result.State = "Denied"
	result.Failure = &core.Failure{Code: ReviewDeniedCode, Reason: review.Reason}
	result.Data = approvalReviewDeniedData(review.Risk, review.Reason)
	return false
}

func RuleAllow(reason string) Outcome {
	at := time.Now().UTC()
	return Outcome{Source: "rule", Category: ReadOnly, Decision: "allow", Risk: "low", Reason: reason, ReasonCode: "routine", StartedAt: at, CompletedAt: at}
}
