package app

import (
	"context"
	"errors"

	"github.com/superquail/quailharness/core"
)

// A concurrent dispatch must either have crossed its durable dispatch boundary
// first, or observe the newer instruction before it starts an effect.
func appendInstruction(tx Transaction, run *runRow, root *taskRow, msg core.Message) error {
	if run.ApprovalID != "" {
		if err := closeApprovals(tx, run.ID, ""); err != nil {
			return err
		}
		run.ApprovalID, run.WaitReason = "", ""
	}
	if err := supersedeChildren(tx, root); err != nil {
		return err
	}
	root.InstructionVersion++
	root.Inbox = append(root.Inbox, msg)
	if err := put(tx, "tasks", root.ID, *root); err != nil {
		return err
	}
	f, err := get[executionFrame](tx, "frames", root.ID)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if f.TurnID != "" && f.summaryPlan() == nil && f.InstructionVersion+1 == root.InstructionVersion {
		return emit(tx, run, Event{Kind: "model.superseded", TaskID: root.ID, TurnID: f.TurnID})
	}
	return nil
}

// Do not broadcast the user's text or the parent's authority to delegates.
// Their workers finish already-dispatched operations and retain the receipts.
func supersedeChildren(tx Transaction, parent *taskRow) error {
	for _, id := range parent.Children {
		child, err := get[childRow](tx, "instances", id)
		if err != nil {
			return err
		}
		if child.RunID != parent.RunID || child.ParentID != parent.ID {
			return core.ErrConflict
		}
		if terminal(child.State) {
			continue
		}
		task, err := get[taskRow](tx, "tasks", child.TaskID)
		if err != nil {
			return err
		}
		if err := supersedeChildren(tx, &task); err != nil {
			return err
		}
		if task.Cancel || task.State == "Committing" || child.Report != nil {
			continue
		}
		task.Cancel, task.Note = true, "Superseded by new user instructions"
		task.Version++
		child.Superseded = true
		if err := put(tx, "tasks", task.ID, task); err != nil {
			return err
		}
		if err := put(tx, "instances", child.ID, child); err != nil {
			return err
		}
	}
	return nil
}

type instructionVersionKey struct{}

func withInstruction(ctx context.Context, version int64) context.Context {
	return context.WithValue(ctx, instructionVersionKey{}, version)
}

func staleInstruction(ctx context.Context, t taskRow) bool {
	version, bound := ctx.Value(instructionVersionKey{}).(int64)
	return bound && version != t.InstructionVersion
}

var errSuperseded = errors.New("superseded by new user instructions")

// Cancel only model requests and waits. An executing tool must return its
// actual receipt. The persisted version also covers other local processes.
func (e *Engine) watchInstruction(ctx context.Context, t taskRow) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			changed := e.watch()
			current, err := read[taskRow](ctx, e, "tasks", t.ID)
			if err != nil {
				cancel(err)
				return
			}
			if current.Cancel || current.InstructionVersion != t.InstructionVersion {
				cancel(errSuperseded)
				return
			}
			if e.wait(ctx, changed) != nil {
				return
			}
		}
	}()
	return ctx, func() { cancel(context.Canceled); <-done }
}
