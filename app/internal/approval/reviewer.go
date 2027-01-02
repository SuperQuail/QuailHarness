package approval

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

// Reviewer never receives tools. Recheck runs outside the host's store
// transaction, before each retry or evidence expansion.
type Reviewer struct {
	Deadline time.Duration
	Backoff  []time.Duration
	Sleep    func(context.Context, time.Duration) error
	Recheck  func(context.Context) (string, error)
}

const MaxInspections = 2

func (r Reviewer) Review(ctx context.Context, model core.LanguageModel, prompt *Prompt) (out Outcome, err error) {
	out.Source = "model"
	out.StartedAt = time.Now().UTC()
	defer func() { out.CompletedAt = time.Now().UTC() }()
	reviewCtx, cancel := context.WithTimeout(ctx, r.Deadline)
	defer cancel()
	retries, outages := 0, 0
	for {
		if out.Attempts > 0 && reviewCtx.Err() == nil {
			if out.FailureReason != "" {
				if retries >= len(r.Backoff) || (out.FailureReason != "unavailable" && retries >= 1) {
					return out, nil
				}
				if err := r.Sleep(reviewCtx, r.Backoff[retries]); err != nil && reviewCtx.Err() == nil {
					out.FailureReason = "timeout"
					return out, nil
				}
				retries++
			}
			if reviewCtx.Err() == nil {
				stale, checkErr := r.Recheck(reviewCtx)
				if checkErr != nil && reviewCtx.Err() == nil {
					out.FailureReason = "unavailable"
					return out, nil
				}
				if stale != "" {
					out.StaleReason = stale
					out.FailureReason = "stale"
					return out, nil
				}
			}
		}
		if ctx.Err() != nil {
			out.FailureReason = "cancelled"
			return out, ctx.Err()
		}
		if reviewCtx.Err() != nil {
			out.FailureReason = "timeout"
			return out, nil
		}
		out.Attempts++
		reply, generateErr := core.Generate(reviewCtx, model, prompt.Request())
		addApprovalUsage(&out.Usage, reply.Usage)
		if ctx.Err() != nil {
			out.FailureReason = "cancelled"
			return out, ctx.Err()
		}
		if reviewCtx.Err() != nil {
			out.FailureReason = "timeout"
			return out, nil
		}
		switch {
		case errors.Is(generateErr, context.DeadlineExceeded):
			out.FailureReason = "timeout"
		case errors.Is(generateErr, core.ErrInvalid), errors.Is(generateErr, core.ErrDenied), approvalReplyHasToolCall(reply):
			out.FailureReason = "invalid_output"
		case generateErr != nil:
			out.FailureReason = "unavailable"
			if !retryable(generateErr) {
				return out, nil
			}
			outages++
			// Only a sustained transport/provider outage can request the separate
			// human gate. Invalid output, policy errors, timeout, cancellation and
			// a missing model remain terminal failures.
			if outages == 3 && out.Attempts == outages {
				out.Source, out.Decision, out.Risk = "fallback", "ask", "high"
				out.FailureReason, out.ReasonCode = "", "reviewer_unavailable"
				out.Reason = "The reviewer service was unavailable after three attempts. Verify the entire operation before consenting."
				return out, nil
			}
		default:
			v, parseErr := parseVerdict(reply.Text)
			if parseErr != nil || v.Decision == "inspect" && !prompt.offered(v.EvidenceID) {
				out.FailureReason = "invalid_output"
				// Use the existing single invalid-output retry, without repeating an
				// impossible request or reflecting anything the model supplied.
				if retries == 0 && len(r.Backoff) > 0 && inspectionRequest(core.UnwrapJSONBlock(reply.Text)) {
					prompt.closeInspection()
				}
				continue
			}
			out.FailureReason = ""
			if v.Decision == "inspect" {
				if out.Inspections < MaxInspections && prompt.expand(v.EvidenceID) {
					out.Inspections++
					continue
				}
				// Valid evidence that cannot fit must never become an allow.
				v.Decision, v.ReasonCode = "ask", "insufficient_evidence"
				v.Reason = "Required evidence could not fit in the review. Verify the operation before consenting."
			}
			out.Decision, out.Risk, out.Reason, out.ReasonCode = v.Decision, v.Risk, v.Reason, v.ReasonCode
			if out.ReasonCode == "" && v.Decision == "ask" {
				out.ReasonCode = "additional_consent"
			}
			return out, nil
		}
	}
}

func Wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func usageObserved(u core.Usage) bool {
	return u.CacheReadTokens != nil || u.CacheWriteTokens != nil || u.InputTokens != nil || u.OutputTokens != nil ||
		u.CostMicroUSD != nil || u.Calls != 0 || u.ElapsedMillis != 0 || u.UnknownCount != 0
}

func addApprovalUsage(dst *core.Usage, u core.Usage) {
	if !usageObserved(u) {
		return
	}
	add := func(dst **int64, src *int64) {
		if src != nil {
			if *dst == nil {
				*dst = new(int64)
			}
			**dst += *src
		}
	}
	add(&dst.CacheReadTokens, u.CacheReadTokens)
	add(&dst.CacheWriteTokens, u.CacheWriteTokens)
	add(&dst.InputTokens, u.InputTokens)
	add(&dst.OutputTokens, u.OutputTokens)
	add(&dst.CostMicroUSD, u.CostMicroUSD)
	dst.UnknownCount += u.UnknownCount
	if u.CostMicroUSD == nil && u.UnknownCount == 0 {
		dst.UnknownCount++
	}
	dst.ElapsedMillis += u.ElapsedMillis
	dst.Calls += u.Calls
}

func approvalReplyHasToolCall(reply core.Reply) bool {
	for _, p := range reply.Parts {
		if p.Kind == "tool_call" {
			return true
		}
	}
	return len(reply.Calls) > 0
}

// retryable accepts only transport failures and HTTP 408, 429
// and 5xx. Provider, configuration, authorization and input errors are final.
func retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	message := err.Error()
	if strings.HasPrefix(message, "model transport:") {
		return true
	}
	const marker = "model provider HTTP "
	i := strings.LastIndex(message, marker)
	if i < 0 {
		return false
	}
	rest := message[i+len(marker):]
	j := 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j == 0 {
		return false
	}
	code, convErr := strconv.Atoi(rest[:j])
	if convErr != nil {
		return false
	}
	return code == 408 || code == 429 || code >= 500 && code <= 599
}
