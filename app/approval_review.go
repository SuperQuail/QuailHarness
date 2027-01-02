package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

// Review failure codes are stable tool-feedback categories. They are never
// provider error text.
const (
	ReviewDeniedCode = "AUTO_REVIEW_DENIED"
	ReviewFailedCode = "AUTO_REVIEW_FAILED"

	approvalReviewMaxAttempts = 3
	approvalReviewReasonBytes = 1000
)

// Test seams. Production values give three attempts an overall 90 second
// deadline and 200ms/400ms retry delays.
var (
	approvalReviewDeadline = 90 * time.Second
	approvalReviewBackoff  = []time.Duration{200 * time.Millisecond, 400 * time.Millisecond}
	approvalReviewSleep    = waitApprovalReview

	// Hooks used by tests to change state during a review or between the
	// review record and the dispatch re-check. They are nil in production.
	approvalReviewAfterDecision func()
	approvalReviewAfterRecord   func()
)

func waitApprovalReview(ctx context.Context, d time.Duration) error {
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

// ApprovalReview is the durable audit record for one independent review of
// one tool call. It stores digests, the validated verdict and usage only; raw
// prompts, arguments, tool output and credentials are never persisted here.
type ApprovalReview struct {
	ApprovalBinding
	ID             string
	CallID         string
	TaskVersion    int64
	SessionVersion int64
	PromptDigest   string
	EvidenceDigest string
	Decision       string
	Risk           string
	Reason         string
	Attempts       int
	FailureReason  string
	StaleReason    string
	StartedAt      time.Time
	CompletedAt    time.Time
	ConsumedAt     *time.Time
	Usage          core.Usage
}

type approvalReviewOutcome struct {
	Decision      string
	Risk          string
	Reason        string
	Attempts      int
	FailureReason string
	StaleReason   string
	Usage         core.Usage
	StartedAt     time.Time
	CompletedAt   time.Time
}

type approvalReviewDraft struct {
	Snapshot approvalSnapshot
	Outcome  approvalReviewOutcome
}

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

var (
	errApprovalReviewInputBudget = fmt.Errorf("approval review evidence exceeds its budget")
	errApprovalReviewFailed      = fmt.Errorf("%w: AI approval review failed", core.ErrDenied)
	errApprovalReviewOutput      = errors.New("approval review output is invalid")
)

// The tool, host delegation and post-confirmation paths share an immutable
// proposal, retry budget and cancellation audit.
func (e *Engine) reviewProposal(ctx context.Context, t taskRow, c callRow, def core.ToolDef, authorized toolAuthorization) (approvalReviewDraft, error) {
	snap, err := e.approvalSnapshotNow(ctx, t, c.Call, def)
	if err != nil && !errors.Is(err, errApprovalReviewInputBudget) {
		return approvalReviewDraft{}, err
	}
	// The host policy and target probes ran outside the store. Never send
	// this proposal to the reviewer under a different authorization.
	if authorized != snap.authorization || c.InstructionVersion != snap.InstructionVersion || staleInstruction(ctx, t) {
		return approvalReviewDraft{}, core.ErrDenied
	}
	return e.reviewSnapshot(ctx, snap, c, def, err)
}

// Inference runs outside the store for both active calls and new delegations
// requested against a stopped task. Only a validated snapshot may be used.
func (e *Engine) reviewSnapshot(ctx context.Context, snap approvalSnapshot, c callRow, def core.ToolDef, err error) (approvalReviewDraft, error) {
	if err != nil && !errors.Is(err, errApprovalReviewInputBudget) {
		return approvalReviewDraft{}, err
	}
	snap.bindTarget(c.Call, c.CommandBinding)
	draft := approvalReviewDraft{Snapshot: snap}
	started := now()
	if err != nil {
		draft.Outcome = approvalReviewOutcome{StartedAt: started, CompletedAt: started, FailureReason: "input_budget"}
		return draft, nil
	}
	model, err := e.resolveReviewer(ctx, snap.ModelID)
	if err != nil {
		draft.Outcome = approvalReviewOutcome{StartedAt: started, CompletedAt: now(), FailureReason: "unavailable"}
		err = ctx.Err()
	} else {
		draft.Outcome, err = e.runApprovalReview(ctx, model, draft.Snapshot, c, def)
	}
	if err != nil {
		e.recordCancelledApprovalReview(ctx, draft, c.Result.CallID)
	}
	return draft, err
}

func usageObserved(u core.Usage) bool {
	return u.CacheReadTokens != nil || u.CacheWriteTokens != nil || u.InputTokens != nil || u.OutputTokens != nil ||
		u.CostMicroUSD != nil || u.Calls != 0 || u.ElapsedMillis != 0 || u.UnknownCount != 0
}

func addApprovalUsage(dst *core.Usage, u core.Usage) {
	if !usageObserved(u) {
		return
	}
	sumUsage(dst, u)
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

// The reviewer has no tools. Retries can only repeat inference, never dispatch.
func (e *Engine) runApprovalReview(ctx context.Context, model core.LanguageModel, snap approvalSnapshot, c callRow, def core.ToolDef) (out approvalReviewOutcome, err error) {
	out.StartedAt = now()
	defer func() { out.CompletedAt = now() }()
	reviewCtx, cancel := context.WithTimeout(ctx, approvalReviewDeadline)
	defer cancel()
	req := approvalReviewRequest(snap)
	for attempt := 1; attempt <= approvalReviewMaxAttempts; attempt++ {
		if attempt > 1 {
			if err := approvalReviewSleep(reviewCtx, approvalReviewBackoff[attempt-2]); err == nil {
				out.StaleReason, err = e.retryReviewCheck(reviewCtx, snap, c, def)
				if err != nil && reviewCtx.Err() == nil {
					out.FailureReason = "unavailable"
					return out, nil
				}
				if out.StaleReason != "" {
					out.FailureReason = "stale"
					return out, nil
				}
			} else if reviewCtx.Err() == nil {
				out.FailureReason = "timeout"
				return out, nil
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
		out.Attempts = attempt
		reply, generateErr := core.Generate(reviewCtx, model, req)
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
		case errors.Is(generateErr, core.ErrInvalid), errors.Is(generateErr, core.ErrDenied):
			out.FailureReason = "invalid_output"
		case generateErr != nil:
			out.FailureReason = "unavailable"
			if !approvalReviewRetryable(generateErr) {
				return out, nil
			}
		case approvalReplyHasToolCall(reply):
			out.FailureReason = "invalid_output"
		default:
			decision, risk, reason, parseErr := parseApprovalReviewOutput(reply.Text)
			if parseErr == nil {
				out.Decision, out.Risk, out.Reason = decision, risk, reason
				out.FailureReason = ""
				return out, nil
			}
			out.FailureReason = "invalid_output"
		}
		// Provider timeouts and malformed replies get at most one retry.
		if out.FailureReason != "unavailable" && attempt >= 2 {
			return out, nil
		}
	}
	return out, nil
}

// approvalReviewRetryable accepts only transport failures and HTTP 408, 429
// and 5xx. Provider, configuration, authorization and input errors are final.
func approvalReviewRetryable(err error) bool {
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

// parseApprovalReviewOutput accepts exactly one JSON object with exactly the
// three string members and no other text. It walks JSON tokens itself so
// duplicate keys, trailing text, nesting and non-string values are rejected.
func parseApprovalReviewOutput(text string) (decision, risk, reason string, err error) {
	s := strings.TrimSpace(text)
	if s == "" {
		return "", "", "", errApprovalReviewOutput
	}
	decoder := json.NewDecoder(strings.NewReader(s))
	token, tokenErr := decoder.Token()
	if tokenErr != nil {
		return "", "", "", errApprovalReviewOutput
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return "", "", "", errApprovalReviewOutput
	}
	fields := make(map[string]json.RawMessage, 3)
	for decoder.More() {
		keyToken, keyErr := decoder.Token()
		key, ok := keyToken.(string)
		if keyErr != nil || !ok {
			return "", "", "", errApprovalReviewOutput
		}
		if _, duplicate := fields[key]; duplicate {
			return "", "", "", errApprovalReviewOutput
		}
		var value json.RawMessage
		if decodeErr := decoder.Decode(&value); decodeErr != nil {
			return "", "", "", errApprovalReviewOutput
		}
		switch key {
		case "decision", "risk", "reason":
		default:
			return "", "", "", errApprovalReviewOutput
		}
		fields[key] = value
	}
	closeToken, closeErr := decoder.Token()
	if closeErr != nil {
		return "", "", "", errApprovalReviewOutput
	}
	if delim, ok := closeToken.(json.Delim); !ok || delim != '}' {
		return "", "", "", errApprovalReviewOutput
	}
	if _, tailErr := decoder.Token(); !errors.Is(tailErr, io.EOF) {
		return "", "", "", errApprovalReviewOutput
	}
	if len(fields) != 3 {
		return "", "", "", errApprovalReviewOutput
	}
	if json.Unmarshal(fields["decision"], &decision) != nil ||
		json.Unmarshal(fields["risk"], &risk) != nil ||
		json.Unmarshal(fields["reason"], &reason) != nil {
		return "", "", "", errApprovalReviewOutput
	}
	if decision != "allow" && decision != "ask" && decision != "deny" {
		return "", "", "", errApprovalReviewOutput
	}
	if risk != "low" && risk != "medium" && risk != "high" {
		return "", "", "", errApprovalReviewOutput
	}
	if strings.TrimSpace(reason) == "" || len(reason) > approvalReviewReasonBytes {
		return "", "", "", errApprovalReviewOutput
	}
	if decision == "allow" && risk == "high" {
		return "", "", "", errApprovalReviewOutput
	}
	return decision, risk, reason, nil
}

func newApprovalReviewRecord(draft approvalReviewDraft, callID string) ApprovalReview {
	snap := draft.Snapshot
	outcome := draft.Outcome
	return ApprovalReview{
		ID: uid(), CallID: callID, ApprovalBinding: snap.ApprovalBinding,
		TaskVersion: snap.TaskVersion, SessionVersion: snap.SessionVersion,
		PromptDigest: snap.PromptDigest, EvidenceDigest: snap.EvidenceDigest,
		Decision: outcome.Decision, Risk: outcome.Risk, Reason: outcome.Reason,
		Attempts: outcome.Attempts, FailureReason: outcome.FailureReason, StaleReason: outcome.StaleReason,
		StartedAt: outcome.StartedAt, CompletedAt: outcome.CompletedAt, Usage: outcome.Usage,
	}
}

func approvalReviewDeniedData(risk, reason string) json.RawMessage {
	return raw(map[string]string{"error": ReviewDeniedCode, "risk": risk, "reason": reason})
}

// applyApprovalReviewOutcome records a terminal failure or prepares one allow.
// Only an explicit ask may enter the separate confirmation path.
func applyApprovalReviewOutcome(row *callRow, review ApprovalReview) bool {
	if review.FailureReason != "" || review.Decision == "" {
		reason, next := reviewFailureGuidance(review)
		row.Result.State = "Denied"
		row.Result.Failure = &core.Failure{Code: ReviewFailedCode, Reason: reason, Next: next}
		row.Result.Data = raw(map[string]string{"error": ReviewFailedCode, "reason": reason, "next": next})
		return false
	}
	if review.Decision == "allow" {
		row.Result.State = "Running"
		return true
	}
	row.Result.State = "Denied"
	row.Result.Failure = &core.Failure{Code: ReviewDeniedCode, Reason: review.Reason}
	row.Result.Data = approvalReviewDeniedData(review.Risk, review.Reason)
	return false
}

// ApprovalReviews pages the durable approval-review audit for one run. Each
// record holds digests and the validated verdict only, never raw prompt text.
func (e *Engine) ApprovalReviews(ctx context.Context, runID string, p Page) (PageOf[ApprovalReview], error) {
	var out []ApprovalReview
	err := e.store.View(ctx, func(r Reader) error {
		all, err := rows[ApprovalReview](r, "approval_reviews")
		if err != nil {
			return err
		}
		for _, item := range all {
			if item.RunID == runID {
				out = append(out, item)
			}
		}
		return nil
	})
	if err != nil {
		return PageOf[ApprovalReview]{}, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return pageOf(out, p)
}

// recordCancelledApprovalReview keeps an audit record for a review whose
// caller cancelled. It never converts the cancellation into tool feedback.
func (e *Engine) recordCancelledApprovalReview(ctx context.Context, draft approvalReviewDraft, callID string) {
	if callID == "" {
		callID = uid()
	}
	record := newApprovalReviewRecord(draft, callID)
	record.FailureReason = "cancelled"
	_ = e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		return put(tx, "approval_reviews", record.ID, record)
	})
}

// priorToolCall reproduces mutate's idempotency lookup before a review starts.
// A keyed retry must never run the reviewer again or dispatch a second time.
func (s toolsService) priorToolCall(ctx context.Context, id string, call core.ToolCall, opts []Option) (string, bool, error) {
	o, err := options(opts)
	if err != nil {
		return "", false, err
	}
	return s.lookupToolCall(ctx, id, call, o)
}

func (s toolsService) lookupToolCall(ctx context.Context, id string, call core.ToolCall, o Option) (string, bool, error) {
	if len(o.plans) > 0 {
		return "", false, core.ErrInvalid
	}
	if o.key == "" {
		return "", false, nil
	}
	prior, err := read[operation](ctx, s.Engine, "requests", o.key)
	if errors.Is(err, core.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	hash := digest(raw([]any{"tool.call", []any{id, call}, o.version, o.plans}))
	if prior.Kind != "tool.call" || prior.Hash != hash {
		return "", false, core.ErrConflict
	}
	var callID string
	if err := decode(prior.Value, &callID); err != nil {
		return "", false, err
	}
	return callID, true, nil
}

// requestReviewConfirmation persists the request and the human gate together.
// A prior host approval cannot answer a new request for confirmation.
func requestReviewConfirmation(tx Transaction, run *runRow, task taskRow, c *callRow, review ApprovalReview) error {
	if c.GrantID != "" {
		if _, err := revokeActionGrant(tx, c.GrantID, Option{}); err != nil {
			return err
		}
		c.GrantID, c.EffectState = "", ""
	}
	c.ReviewID = review.ID
	risk := map[string]string{"low": "低风险", "medium": "中风险", "high": "高风险"}[review.Risk]
	ap := makeApproval(task, *c, core.Decision{Verdict: "ask", Reason: risk + " · " + review.Reason})
	c.Result.State, c.Result.ApprovalID = "Pending", ap.ID
	run.ApprovalID = ap.ID
	if run.QuestionID == "" {
		run.WaitReason = "approval"
	}
	run.Version++
	if err := put(tx, "tool_calls", c.Result.CallID, *c); err != nil {
		return err
	}
	if err := put(tx, "approval_reviews", review.ID, review); err != nil {
		return err
	}
	if err := put(tx, "approvals", ap.ID, ap); err != nil {
		return err
	}
	return emit(tx, run, Event{Kind: "tool.pending", TaskID: task.ID, InstanceID: task.InstanceID, ApprovalID: ap.ID, Data: raw(c.Result.CallID)})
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
	record := newApprovalReviewRecord(draft, callID)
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
			ReviewID: record.ID,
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
				record.markStale(reason)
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
		start = applyApprovalReviewOutcome(&row, record)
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
	record := newApprovalReviewRecord(draft, uid())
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

	record := newApprovalReviewRecord(draft, row.Result.CallID)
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
		if current.ReviewID != "" || current.Result.State != "Running" {
			return core.ErrConflict
		}
		if record.FailureReason == "" {
			reason, err := e.recheckApproval(tx, currentTask, current, def, record, hostModel)
			if err != nil {
				return err
			}
			if reason != "" {
				record.markStale(reason)
			}
		}
		if currentTask.requiresReview(record.Mode) && record.Decision == "ask" && record.FailureReason == "" {
			// invoke must return the persisted Pending result without dispatch.
			failed = true
			return requestReviewConfirmation(tx, &run, currentTask, &current, record)
		}
		current.ReviewID = record.ID
		if !applyApprovalReviewOutcome(&current, record) {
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
	row.ReviewID = record.ID
	return nil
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
		authorized = ap.State == "Approved" && ap.ID == c.Result.ApprovalID && ap.ReviewID == review.ID &&
			ap.CallID == c.Result.CallID && ap.TaskID == c.TaskID && ap.RunID == c.RunID &&
			ap.Scope == task.Scope && ap.PolicyID == c.PolicyID && ap.TargetHash == effectTarget(*c)
	}
	valid := review.FailureReason == "" && authorized && review.ID == c.ReviewID &&
		review.CallID == c.Result.CallID && review.RunID == c.RunID && review.TaskID == c.TaskID &&
		review.Root == c.Root && review.Workspace == c.Workspace && review.Tool == c.Call.Tool &&
		review.PolicyID == c.PolicyID && review.PolicyRevision == c.PolicyRevision
	if !valid {
		return e.staleApprovalReview(tx, c, review, "call_changed")
	}
	at := now()
	review.ConsumedAt = &at
	if err = put(tx, "approval_reviews", review.ID, review); err != nil {
		return false, err
	}
	return false, nil
}

func (e *Engine) staleApprovalReview(tx Transaction, c *callRow, review ApprovalReview, reason string) (bool, error) {
	review.markStale(reason)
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
	applyApprovalReviewOutcome(c, review)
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
