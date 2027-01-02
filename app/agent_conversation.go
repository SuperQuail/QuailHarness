package app

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// openAgentConversation runs inside the same admission transaction that
// creates the first worker. There is no parent input or reply to replay.
func (e *Engine) openAgentConversation(tx Transaction, x sessionRow, key string) (runRow, taskRow, error) {
	mode, err := scopedMode(tx, x.Scope, limitMode(e.cfg.Mode, x.AccessMode))
	if err != nil {
		return runRow{}, taskRow{}, err
	}
	run := runRow{
		Run:     Run{ID: uid(), SessionID: x.ID, TaskID: uid(), State: "Running", Version: 1, ChildConversation: true},
		ModelID: x.ModelID, Limits: x.Budget, Started: now(), Key: key,
	}
	t := taskRow{
		Task:    Task{ID: run.TaskID, RunID: run.ID, State: "Running", Version: 1},
		Started: run.Started, SessionID: x.ID, Scope: x.Scope, ModelID: x.ModelID,
		Mode: mode, Role: "main", Attempt: 1,
	}
	x.Busy = run.ID
	x.Version++
	if err = put(tx, "sessions", x.ID, x); err != nil {
		return runRow{}, taskRow{}, err
	}
	if e.owner != nil {
		if err = put(tx, "run_owners", run.ID, e.owner.ID); err != nil {
			return runRow{}, taskRow{}, err
		}
	}
	err = emit(tx, &run, Event{Kind: "run.started", TaskID: t.ID})
	return run, t, err
}

// Only the requesting worker receives a private answer. A normal run append
// would persist it on the main timeline and upload to the wrong task.
func answerAgentQuestion(tx Transaction, r *runRow, text string) error {
	if r.QuestionID == "" || strings.TrimSpace(text) == "" {
		return core.ErrInvalid
	}
	call, err := get[callRow](tx, "tool_calls", r.QuestionID)
	if err != nil {
		return err
	}
	t, err := get[taskRow](tx, "tasks", call.TaskID)
	if err != nil {
		return err
	}
	if t.RunID != r.ID || t.SessionID != r.SessionID || t.InstanceID == "" || t.ID == r.TaskID || t.Cancel || terminal(t.State) {
		return core.ErrConflict
	}
	if err := resolveQuestion(tx, r, t.ID, text); err != nil {
		return err
	}
	msg := core.Message{ID: uid(), RunID: r.ID, Role: "user", Text: text}
	return emit(tx, r, Event{Kind: "agent.message", TaskID: t.ID, InstanceID: t.InstanceID, Data: raw(agentMessage{Message: msg, Sender: "user"})})
}

// A private run uses the normal worker, ownership, cancellation and budget
// mechanisms. Its root only joins children, never dispatches a model request.
func (e *Engine) waitAgentConversation(ctx context.Context, t taskRow) error {
	for {
		if _, err := e.Agents().WaitAll(ctx, t.Children); err != nil {
			return err
		}
		var err error
		t, _, err = e.boundary(ctx, t.ID)
		if err != nil {
			return err
		}
		err = e.update(ctx, func(tx Transaction) error {
			root, err := get[taskRow](tx, "tasks", t.ID)
			if err != nil {
				return err
			}
			r, err := get[runRow](tx, "runs", t.RunID)
			if err != nil {
				return err
			}
			if root.Cancel || r.State == "CancelRequested" {
				return context.Canceled
			}
			if !slices.Equal(t.Children, root.Children) {
				return errChanged
			}
			for _, id := range root.Children {
				child, err := get[childRow](tx, "instances", id)
				if err != nil {
					return err
				}
				if !terminal(child.State) {
					return errChanged
				}
			}
			root.State = "Committing"
			return put(tx, "tasks", root.ID, root)
		})
		if !errors.Is(err, errChanged) {
			return err
		}
	}
}

func (e *Engine) finishAgentConversation(ctx context.Context, t taskRow, failure error) error {
	return e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return err
		}
		x, err := get[sessionRow](tx, "sessions", t.SessionID)
		if err != nil {
			return err
		}
		if r.TaskID != t.ID || x.Busy != r.ID || r.SessionID != x.ID {
			return core.ErrConflict
		}
		if r.State == "CancelRequested" {
			failure = context.Canceled
		}
		state := stateFor(failure)
		if failure != nil {
			r.Result.Reason = publicError(failure)
		} else {
			for _, id := range t.Children {
				child, err := get[childRow](tx, "instances", id)
				if err != nil {
					return err
				}
				if child.RunID != r.ID || child.ParentID != t.ID || child.validateResult() != nil {
					return core.ErrConflict
				}
				if !child.Superseded && child.State != "Succeeded" {
					state, r.Result.Reason = child.State, child.Result.Reason
				}
			}
		}
		return e.finishRoot(tx, x, t, r, state)
	})
}
