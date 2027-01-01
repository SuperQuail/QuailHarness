package app

import (
	"context"
	"encoding/json"

	"github.com/superquail/quailharness/core"
)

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
