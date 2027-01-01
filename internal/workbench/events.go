package workbench

import (
	"context"
	"encoding/json"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func (h *host) watchRun(ctx context.Context, e *app.Engine, q request, emit func(object) error) error {
	run, err := e.Runs().Status(ctx, q.RunID)
	if err != nil {
		return err
	}
	if run.ID != q.RunID || run.SessionID != q.SessionID || run.TaskID == "" {
		return core.ErrDenied
	}
	s, err := h.activitySession(ctx, e, q)
	if err != nil {
		return err
	}
	if s.HistoryOnly || s.ID != run.SessionID {
		return core.ErrDenied
	}
	if q.After < 0 || q.After > run.Cursor {
		return core.ErrCursorExpired
	}
	var instanceID string
	if q.Op == "watchAgent" {
		// The browser names a task, never an instance. Recheck the same
		// session, delegation and direct parent as agentDetail on every
		// connection, without replaying the conversation for authorization.
		child, err := s.AgentDetailAfter(ctx, run.ID, q.TaskID, run.Cursor)
		if err != nil {
			return err
		}
		if child.InstanceID == "" || child.Run.TaskID != run.TaskID {
			return core.ErrDenied
		}
		instanceID = child.InstanceID
	}
	_, online := h.online.Load(q.WorkspaceID)
	return e.WatchRun(ctx, run.ID, q.After, func(ev app.Event) error {
		if ev.RunID != run.ID {
			return core.ErrCursorExpired
		}
		if online {
			if current, ok := h.online.Load(q.WorkspaceID); !ok || current != e {
				return core.ErrDenied
			}
		}
		// Bot grants can be withdrawn while the subscriber is connected.
		if s.Scope != q.WorkspaceID {
			if err := h.checkDispatch(ctx, q.WorkspaceID, s.SessionInfo, run); err != nil {
				return err
			}
		}
		var data any
		if instanceID != "" {
			if !agentWatchEvent(ev, q.TaskID, instanceID) {
				return nil
			}
			if !ev.Persistent {
				data = publicRunData(ev)
			}
		} else if ev.TaskID == run.TaskID {
			data = publicRunData(ev)
		} else if !ev.Persistent {
			return nil
		}
		// The main stream consumes every durable sequence, including child
		// records whose contents belong exclusively in agentDetail.
		return emit(object{"kind": ev.Kind, "seq": ev.Seq, "persistent": ev.Persistent, "runID": ev.RunID,
			"taskID": ev.TaskID, "turnID": ev.TurnID, "version": ev.Version, "data": data})
	})
}

// Only the selected instance can publish a cumulative reasoning preview.
// Durable records are notifications: agentDetail owns committed content,
// supersession and its cursor. Never stream worker prose or tool arguments.
func agentWatchEvent(ev app.Event, taskID, instanceID string) bool {
	if ev.TaskID != taskID {
		return false
	}
	if ev.Persistent && ev.Kind == "model.superseded" && ev.InstanceID == "" {
		// A model switch invalidates the task's turn without an instance ID.
		return ev.TurnID != ""
	}
	if ev.InstanceID != instanceID {
		return false
	}
	if !ev.Persistent {
		return ev.Kind == "model.reasoning.preview" && ev.TurnID != ""
	}
	switch ev.Kind {
	case "model.reasoning", "model.step_text", "model.completed", "model.retrying", "model.superseded":
		return ev.TurnID != ""
	case "agent.interrupt", "agent.finished":
		return true
	}
	return false
}

// Decode only public, typed payloads. In particular never forward a raw
// compaction plan, tool receipt, retry diagnostic, child report or message.
func publicRunData(ev app.Event) any {
	switch ev.Kind {
	case "context.usage":
		var usage app.ContextUsage
		if json.Unmarshal(ev.Data, &usage) == nil && usage.Version > 0 && usage.TurnID == ev.TurnID {
			return usage
		}
	case "todo.updated":
		var plan app.TodoPlan
		if json.Unmarshal(ev.Data, &plan) == nil && plan.Version > 0 && plan.Items != nil {
			return plan
		}
	case "model.preview", "model.step_text", "model.reasoning.preview", "model.reasoning":
		var preview struct {
			Text          string `json:"text"`
			ReasoningKind string `json:"reasoningKind,omitempty"`
		}
		if json.Unmarshal(ev.Data, &preview) == nil && preview.Text != "" {
			return preview
		}
	case "model.retrying":
		var retry struct {
			Attempt int `json:"attempt"`
			Limit   int `json:"limit"`
		}
		if json.Unmarshal(ev.Data, &retry) == nil && retry.Attempt > 0 && retry.Limit > 0 {
			return retry
		}
	case "model.tool":
		return object{"state": "preparing"}
	}
	return nil
}
