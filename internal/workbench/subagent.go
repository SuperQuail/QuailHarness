package workbench

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// The browser identifies a task, never an agent instance. Only a child listed
// by its actual parent is controllable. This excludes manual tasks and roots.
func resolveChild(ctx context.Context, e *app.Engine, q request) (app.Run, app.Task, app.Child, error) {
	if q.WorkspaceID == "" || q.SessionID == "" || q.RunID == "" || q.TaskID == "" {
		return app.Run{}, app.Task{}, app.Child{}, core.ErrInvalid
	}
	run, err := e.Runs().Status(ctx, q.RunID)
	if err != nil {
		return app.Run{}, app.Task{}, app.Child{}, err
	}
	if run.SessionID != q.SessionID || run.TaskID == q.TaskID {
		return app.Run{}, app.Task{}, app.Child{}, core.ErrDenied
	}
	task, err := e.Tasks().Get(ctx, q.TaskID)
	if err != nil {
		return app.Run{}, app.Task{}, app.Child{}, err
	}
	if task.RunID != run.ID || task.ParentID == "" {
		return app.Run{}, app.Task{}, app.Child{}, core.ErrDenied
	}
	children, err := e.Agents().List(ctx, task.ParentID)
	if err != nil {
		return app.Run{}, app.Task{}, app.Child{}, err
	}
	for _, child := range children {
		if child.TaskID == task.ID {
			return run, task, child, nil
		}
	}
	return app.Run{}, app.Task{}, app.Child{}, core.ErrDenied
}

// Called under the same ownership guard as direct session mutations.
func agentControl(ctx context.Context, e *app.Engine, s *app.Session, q request) (object, error) {
	if q.Version < 1 || q.Action == "stop" && (q.Text != "" || q.SessionVersion != 0) || q.Action == "send" && strings.TrimSpace(q.Text) == "" ||
		len(q.Attachments) != 0 || len(q.FileReferences) != 0 {
		return nil, core.ErrInvalid
	}
	_, _, child, err := resolveChild(ctx, e, q)
	if err != nil {
		return nil, err
	}
	agents := e.Agents()
	opts := []app.Option{app.Key("workbench/agent/" + q.Key), app.Expect(q.Version)}
	var state string
	switch q.Action {
	case "send":
		if q.SessionVersion != 0 {
			// A separate admission key covers the original task and session
			// versions even when the continuation has already finished.
			to, err := s.ContinueAgent(ctx, app.AgentFollowup{
				RunID: q.RunID, TaskID: q.TaskID, SessionVersion: q.SessionVersion, Text: q.Text,
			}, opts...)
			if err != nil {
				return nil, err
			}
			return object{"state": "Accepted", "runID": to.RunID, "taskID": to.TaskID}, nil
		}
		// The transactional send checks both states after replaying an
		// accepted key, even if the worker has since finished.
		var rec app.Receipt
		rec, err = agents.Send(ctx, child.ID, q.Text, opts...)
		state = rec.State
	case "stop":
		// The App checks the saved key before live state, even if the run
		// finished while another window was waiting for the first reply.
		// A slow model must not hold the Bot ownership lock indefinitely.
		wait, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		defer cancel()
		var rec app.Receipt
		rec, err = agents.Interrupt(wait, child.ID, "", opts...)
		state = rec.State
		// A timeout before admission cannot establish that Stop committed.
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && state == "CancelRequested" {
			err = nil
		}
	default:
		return nil, core.ErrInvalid
	}
	if err != nil {
		return nil, err
	}
	return object{"state": state}, nil
}
