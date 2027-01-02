package app

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/core"
)

type approvalRow = approval.Confirmation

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

func makeApproval(t taskRow, c callRow, d core.Decision) approvalRow {
	ap := Approval{ReasonCode: "additional_consent", ID: uid(), TaskID: t.ID, CallID: c.Result.CallID, Applicant: t.InstanceID, Purpose: c.Call.Tool.Name, TargetHash: effectTarget(c), Baseline: callBaseline(c.Call), Version: 1, Risk: d.Reason, ReviewID: c.ReviewID, WorkspaceEscalation: c.WorkspaceEscalation}
	if _, ok := BuiltinTool(c.Call.Tool.Name); ok {
		ap.ExpiresAt = approval.Deadline(c.Call, now())
	}
	f := c.CommandBinding.File
	ap.ExternalRead = f.Path != "" && !f.Trusted && c.CommandBinding.FileGrant == ""
	if c.ReviewID != "" || commandTool(c.Call) || c.Workspace.ID != "" || ap.ExternalRead {
		ap.Root, ap.NodeID = c.Root, nodeFor(t)
		if ap.Applicant == "" {
			ap.Applicant = t.ID
		}
	}
	ap.Describe(c.Call, commandTool(c.Call), f.Path, c.CommandBinding.Preflight.Reason)
	return approvalRow{Approval: ap, RunID: t.RunID, Scope: t.Scope, State: "Pending", PolicyID: c.PolicyID}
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
	ap := makeApproval(task, *c, core.Decision{Verdict: "ask", Reason: review.ConfirmationReason()})
	ap.ReasonCode = review.ReasonCode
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

func closeApprovals(tx Transaction, runID, taskID string) error {
	return visitRows(tx, "approvals", func(id string, ap approvalRow) error {
		if ap.RunID != runID || taskID != "" && ap.TaskID != taskID || ap.State != "Pending" {
			return nil
		}
		c, err := get[callRow](tx, "tool_calls", ap.CallID)
		if err != nil {
			return err
		}
		ap.State = "Cancelled"
		ap.ResolvedAt = now()
		ap.Version++
		c.Result.State = "Cancelled"
		c.Result.Failure = &core.Failure{Code: "cancelled", Reason: "task ended before approval"}
		if err = put(tx, "tool_calls", ap.CallID, c); err != nil {
			return err
		}
		return put(tx, "approvals", id, ap)
	})
}

func refreshApproval(tx Transaction, r *runRow) error {
	r.ApprovalID = ""
	if r.WaitReason == "approval" {
		r.WaitReason = ""
	}
	xs, err := rows[approvalRow](tx, "approvals")
	if err != nil {
		return err
	}
	for _, x := range xs {
		if x.RunID == r.ID && x.State == "Pending" {
			r.ApprovalID = x.ID
			if r.QuestionID == "" {
				r.WaitReason = "approval"
			}
			break
		}
	}
	return nil
}

func (a approvalsService) Pending(ctx context.Context, scope string) ([]Approval, error) {
	aps, err := list[approvalRow](ctx, a.Engine, "approvals")
	if err != nil {
		return nil, err
	}
	var out []Approval
	for _, x := range aps {
		if x.State == "Pending" && (scope == "" || x.Scope == scope) {
			out = append(out, x.Approval)
		}
	}
	return out, nil
}

func (a approvalsService) Get(ctx context.Context, id string) (Approval, error) {
	x, err := read[approvalRow](ctx, a.Engine, "approvals", id)
	return x.Approval, err
}

func (a approvalsService) Resolve(ctx context.Context, in Resolution, opts ...Option) (Receipt, error) {
	if in.Choice != core.Deny && in.Choice != core.AllowOnce && in.Choice != core.AllowSessionRead {
		return Receipt{}, core.ErrInvalid
	}
	if ctx.Value(childIdentity{}) != nil {
		return Receipt{}, core.ErrDenied
	}
	var start bool
	rec, err := mutate(ctx, a.Engine, "approval.resolve", in, opts, func(tx Transaction, o Option) (Receipt, error) {
		ap, err := get[approvalRow](tx, "approvals", in.ApprovalID)
		if err != nil {
			return Receipt{}, err
		}
		if ap.State == "Expired" {
			return Receipt{}, ErrApprovalExpired
		}
		if err = requireVersion(o, ap.Version); err != nil {
			return Receipt{}, err
		}
		if ap.State != "Pending" {
			return Receipt{}, core.ErrConflict
		}
		r, err := get[runRow](tx, "runs", ap.RunID)
		if err != nil {
			return Receipt{}, err
		}
		if a.blockedSessions[r.SessionID] {
			return Receipt{}, ErrHistoryOnly
		}
		row, err := get[callRow](tx, "tool_calls", ap.CallID)
		if err != nil {
			return Receipt{}, err
		}
		task, err := get[taskRow](tx, "tasks", row.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		if terminal(r.State) || r.State == "CancelRequested" || task.Cancel || task.InstructionVersion != row.InstructionVersion ||
			row.Result.State != "Pending" || ap.TargetHash != effectTarget(row) || row.Root != task.root(a.cfg.Root) || row.Workspace != task.Workspace ||
			ap.ID != in.ApprovalID || row.Result.ApprovalID != ap.ID || row.Result.CallID != ap.CallID || row.TaskID != ap.TaskID || row.RunID != ap.RunID || row.ReviewID != ap.ReviewID {
			return Receipt{}, core.ErrConflict
		}
		if ap.Expired(now()) {
			return a.expireApproval(tx, ap)
		}
		if in.Choice == core.AllowSessionRead {
			if !ap.ExternalRead || row.CommandBinding.File.Path == "" || row.CommandBinding.File.Trusted ||
				row.CommandBinding.SessionID != task.SessionID || task.ParentID != "" || task.InstanceID != "" ||
				(row.Call.Tool.Name != "read_file" && row.Call.Tool.Name != "read_image") {
				return Receipt{}, core.ErrDenied
			}
			row.RememberFile = true
		}
		ap.Version++
		ap.State = "Denied"
		ap.ResolutionKey, ap.DecisionReason, ap.ResolvedAt = o.key, in.Reason, now()
		row.Result.State = "Denied"
		row.Result.Failure = &core.Failure{Code: "denied", Reason: in.Reason, ReasonCode: "approval_denied"}
		if in.Choice == core.AllowOnce || in.Choice == core.AllowSessionRead {
			if commandTool(row.Call) {
				if !row.matchesCommandApproval(ap) || ap.ID != in.ApprovalID {
					return Receipt{}, core.ErrDenied
				}
				if er := a.checkCommandBinding(tx, task, row); er != nil {
					return Receipt{}, er
				}
			}
			mode, er := a.attemptMode(tx, task)
			if er != nil {
				return Receipt{}, er
			}
			if ap.ReviewID != "" && (!task.requiresReview(mode) || task.Cancel || terminal(task.State) || ap.Scope != task.Scope ||
				ap.Root != row.Root || ap.Purpose != row.Call.Tool.Name || string(raw(json.RawMessage(ap.Arguments))) != string(raw(row.Call.Args))) {
				return Receipt{}, core.ErrDenied
			}
			if mode == core.ReadOnly && (WriteTool(row.Call.Tool.Name) || row.Call.Tool.Name == "job_stop") {
				return Receipt{}, core.ErrDenied
			}
			policy, revision, er := scopePolicy(tx, ap.Scope)
			if er != nil {
				return Receipt{}, er
			}
			if row.PolicyID != policy || row.PolicyRevision != revision {
				return Receipt{}, core.ErrDenied
			}
			row.GrantID = grantKey(ap.ID)
			if ap.ReviewID == "" && task.requiresReview(mode) {
				row.HostConfirmation = true
			}
			ap.State = "Approved"
			row.Result.State = "Running"
			row.Result.Failure = nil
			// A synthetic host delegation has more options than the public tool.
			// Never reinterpret those arguments through the model tool handler.
			start = !row.HostSpawn
			prepareEffect(&row)
		}
		if err = put(tx, "tool_calls", ap.CallID, row); err != nil {
			return Receipt{}, err
		}
		if err = put(tx, "approvals", ap.ID, ap); err != nil {
			return Receipt{}, err
		}
		if in.Choice == core.AllowOnce || in.Choice == core.AllowSessionRead {
			if err = issueGrant(tx, ap, row); err != nil {
				return Receipt{}, err
			}
		}
		if r.ApprovalID == ap.ID {
			if err = refreshApproval(tx, &r); err != nil {
				return Receipt{}, err
			}
		}
		r.Version++
		return Receipt{ID: ap.ID, State: ap.State, Version: ap.Version, CallID: ap.CallID, ActionID: row.Result.ActionID}, emit(tx, &r, Event{Kind: "approval.resolved", ApprovalID: ap.ID, TaskID: ap.TaskID})
	})
	if err == nil && rec.State == "Expired" {
		return rec, ErrApprovalExpired
	}
	if err == nil && start {
		_, err = a.invoke(ctx, rec.CallID, true)
	}
	return rec, err
}

const approvalTimeoutCode = "approval_timeout"

var ErrApprovalExpired = errors.New("app: human approval timed out")

// Only create timers after commit. Engine shutdown cancels waits without
// changing persisted deadlines. A recovered engine uses the original instant.
func (e *Engine) watchApproval(a Approval) {
	if a.ExpiresAt.IsZero() || a.ID == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return
	}
	if _, loaded := e.deadlines.LoadOrStore(a.ID, struct{}{}); loaded {
		return
	}
	e.wg.Go(func() {
		defer e.deadlines.Delete(a.ID)
		timer := time.NewTimer(time.Until(a.ExpiresAt))
		defer timer.Stop()
		for {
			ch := e.watch()
			current, err := read[approvalRow](e.ctx, e, "approvals", a.ID)
			if err != nil || current.State != "Pending" || current.Version != a.Version {
				return
			}
			select {
			case <-e.ctx.Done():
				return
			case <-ch:
				continue
			case <-timer.C:
				if !a.Expired(now()) {
					timer.Reset(time.Until(a.ExpiresAt))
					continue
				}
				err = e.update(e.ctx, func(tx Transaction) error {
					pending, er := get[approvalRow](tx, "approvals", a.ID)
					if errors.Is(er, core.ErrNotFound) {
						return nil
					}
					if er != nil {
						return er
					}
					if pending.State != "Pending" || pending.Version != a.Version || !pending.Expired(now()) {
						return nil
					}
					_, er = e.expireApproval(tx, pending)
					return er
				})
				if err != nil && e.ctx.Err() == nil {
					e.failStore(err)
				}
				return
			}
		}
	})
}

func (e *Engine) observeApproval(ctx context.Context, result core.ToolResult) {
	if result.State != "Pending" || result.ApprovalID == "" {
		return
	}
	if _, exists := e.deadlines.Load(result.ApprovalID); exists {
		return
	}
	if a, err := e.Approvals().Get(ctx, result.ApprovalID); err == nil {
		e.watchApproval(a)
	}
}

// Resolve and the timer race through the same transaction. Neither can
// create a grant, execute the tool, or replace a decision after expiry.
func (e *Engine) expireApproval(tx Transaction, ap approvalRow) (Receipt, error) {
	c, err := get[callRow](tx, "tool_calls", ap.CallID)
	if err != nil {
		return Receipt{}, err
	}
	run, err := get[runRow](tx, "runs", ap.RunID)
	if err != nil {
		return Receipt{}, err
	}
	if c.Result.State != "Pending" || c.Result.ApprovalID != ap.ID || c.RunID != run.ID || c.TaskID != ap.TaskID || c.Result.CallID != ap.CallID || ap.State != "Pending" {
		return Receipt{}, core.ErrConflict
	}
	ap.State, ap.DecisionReason, ap.ResolvedAt = "Expired", approvalTimeoutCode, now()
	ap.Version++
	c.Result.State = "Denied"
	c.Result.Failure = &core.Failure{Code: approvalTimeoutCode, Reason: approvalTimeoutCode}
	if err = put(tx, "approvals", ap.ID, ap); err != nil {
		return Receipt{}, err
	}
	if err = e.settleTool(tx, &c, "approval_timeout"); err != nil {
		return Receipt{}, err
	}
	if err = refreshApproval(tx, &run); err != nil {
		return Receipt{}, err
	}
	run.Version++
	if err = emit(tx, &run, Event{Kind: "approval.expired", ApprovalID: ap.ID, TaskID: c.TaskID}); err != nil {
		return Receipt{}, err
	}
	return Receipt{ID: ap.ID, State: ap.State, Version: ap.Version, CallID: c.Result.CallID, ActionID: c.Result.ActionID}, emit(tx, &run, Event{Kind: "tool.finished", TaskID: c.TaskID, Data: raw(ap.CallID)})
}
