package app

import (
	"context"
	"sync/atomic"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type parallelGroupKey struct{}

func parallelGroup(ctx context.Context, call core.ToolCall) string {
	if call.Tool.Name != "exec_command" {
		return ""
	}
	group, _ := ctx.Value(parallelGroupKey{}).(string)
	return group
}

// A queued action still has a running ledger entry. The independent queue flag
// affects presentation only. Recovery must never replay an admitted effect.
func (e *Engine) localDispatch(ctx context.Context, t taskRow, c callRow, tc core.ToolContext) context.Context {
	var in jobRequest
	if c.Call.Tool.Name == "exec_command" {
		_ = decode(c.Call.Args, &in)
	}
	var queued atomic.Bool
	mark := func(waiting bool) {
		if queued.Swap(waiting) == waiting {
			return
		}
		err := e.update(e.ctx, func(tx Transaction) error {
			row, err := get[callRow](tx, "tool_calls", c.Result.CallID)
			if err != nil {
				return err
			}
			if row.Result.State != "Running" || row.Queued == waiting {
				return nil
			}
			row.Queued = waiting
			if err := put(tx, "tool_calls", row.Result.CallID, row); err != nil {
				return err
			}
			run, err := get[runRow](tx, "runs", row.RunID)
			if err != nil {
				return err
			}
			kind := "tool.started"
			if waiting {
				kind = "tool.queued"
			}
			return emit(tx, &run, Event{Kind: kind, TaskID: t.ID, InstanceID: t.InstanceID, Data: raw(row.Result.CallID)})
		})
		if err != nil && e.ctx.Err() == nil {
			e.failStore(err)
		}
	}
	return local.WithExecution(ctx, local.Execution{
		ReviewedFiles: c.reviewedFiles, GroupID: c.ParallelGroup, Service: in.Background || in.TTY,
		OnQueued: func() { mark(true) }, OnStarted: func() { mark(false) },
		BeforeStart: func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if c.Call.Tool.Name == "exec_command" {
				r := e.cfg.Runner.(*local.Runner)
				if c.CommandBinding.ProgramRevision != "" {
					revision, err := r.ProgramRevision(ctx, tc)
					if err != nil || revision != c.CommandBinding.ProgramRevision {
						return core.ErrDenied
					}
				}
			}
			return e.verifyWorkspaceDispatch(ctx, c)
		},
	})
}

// A promoted foreground job can remain alive when the next model step is
// issued. Reuse only an actually compatible group from this task and run.
func (e *Engine) commandGroup(ctx context.Context, t taskRow, turn string, from int, calls []core.ProposedCall, r *local.Runner) (string, error) {
	id := digest(raw([]any{t.ID, t.RunID, turn, from}))
	if !e.canManageJobs(t, false) {
		return id, nil
	}
	var active []core.ProposedCall
	var live string
	err := e.store.View(ctx, func(tx Reader) error {
		return visitRows(tx, "jobs", func(_ string, job jobRow) error {
			if job.State != "Running" || job.UntrackedService {
				return nil
			}
			c, err := get[callRow](tx, "tool_calls", job.CallID)
			if err != nil {
				return err
			}
			if c.TaskID != t.ID || c.RunID != t.RunID || c.ParallelGroup == "" || c.Workspace != t.Workspace {
				return nil
			}
			if live != "" && live != c.ParallelGroup {
				live = "-"
				return nil
			}
			live = c.ParallelGroup
			active = append(active, core.ProposedCall{Tool: c.Call.Tool, Args: c.Call.Args})
			return nil
		})
	})
	if err != nil {
		return "", err
	}
	if live != "" && live != "-" && r.ToolBatchSize(append(active, calls...)) == len(active)+len(calls) {
		return live, nil
	}
	return id, nil
}
