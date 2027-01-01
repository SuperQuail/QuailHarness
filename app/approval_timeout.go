package app

import (
	"context"
	"errors"
	"time"

	"github.com/superquail/quailharness/core"
)

const approvalTimeoutCode = "approval_timeout"

var ErrApprovalExpired = errors.New("app: human approval timed out")

// ExpiresAt bounds only the human wait. Zero means no time limit. The
// permission policy, target identity and task lease still apply at launch.
func (a Approval) Expired(at time.Time) bool {
	return !a.ExpiresAt.IsZero() && !at.Before(a.ExpiresAt)
}

func approvalDeadline(call core.ToolCall) time.Time {
	if _, ok := BuiltinTool(call.Tool.Name); !ok {
		return time.Time{}
	}
	var in struct {
		Timeout int64 `json:"approval_timeout_ms"`
	}
	if decode(call.Args, &in) != nil || in.Timeout <= 0 || in.Timeout > 2147483647 {
		return time.Time{}
	}
	return now().Add(time.Duration(in.Timeout) * time.Millisecond)
}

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
