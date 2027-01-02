package app

import (
	"context"
	"slices"

	"github.com/superquail/quailharness/core"
)

// AgentDetail projects a single delegation. The parent's delivery marker,
// private frame, tool calls and other children's results are never loaded.
type AgentDetail struct {
	Run          Run
	InstanceID   string
	Goal         string
	Criteria     []string
	ModelID      string
	ContextUsage *ContextUsage
	Report       *ChildReport
	Messages     []AgentLine
	Reset        bool
}

// AgentLine contains only text intended for display. A child may see private
// user follow-ups in its own detail, never in a sibling's activity.
type AgentLine struct {
	ID, Sender, Text, ReasoningKind, TurnID string
	Seq                                     int64
}

func agentLine(ev Event) (AgentLine, bool) {
	line := AgentLine{ID: ev.ID, Seq: ev.Seq}
	switch ev.Kind {
	case "agent.message", "agent.progress":
		var msg agentMessage
		if decode(ev.Data, &msg) != nil || msg.ID == "" || msg.RunID != ev.RunID || msg.Text == "" ||
			ev.Kind == "agent.message" && msg.Sender != "user" && msg.Sender != "parent" || ev.Kind == "agent.progress" && msg.Sender != "child" {
			return AgentLine{}, false
		}
		line.ID, line.Text, line.Sender = msg.ID, msg.Text, msg.Sender
	case "agent.finished":
		var result ChildResult
		if decode(ev.Data, &result) != nil || result.InstanceID != ev.InstanceID || result.TaskID != ev.TaskID || !terminal(result.State) {
			return AgentLine{}, false
		}
		line.Sender, line.Text = "result", result.Report.Conclusion
		if result.State == "Failed" || result.State == "Cancelled" {
			line.Sender, line.Text = "failure", result.Reason
		}
	case "model.reasoning", "model.step_text":
		var summary reasoningEvent
		if decode(ev.Data, &summary) != nil || summary.Text == "" {
			return AgentLine{}, false
		}
		line.Text, line.Sender, line.ReasoningKind, line.TurnID = summary.Text, "text", summary.ReasoningKind, ev.TurnID
		if ev.Kind == "model.reasoning" {
			line.Sender = "summary"
		}
	default:
		return AgentLine{}, false
	}
	return line, true
}

// AgentDetail checks task, instance and direct parent in the same snapshot.
// A manual task may have a parent but has no delegated instance of its own.
func (s *Session) AgentDetail(ctx context.Context, runID, taskID string) (AgentDetail, error) {
	return s.AgentDetailAfter(ctx, runID, taskID, 0)
}

// AgentDetailAfter rechecks ownership on each read. Only public messages
// after the run cursor are returned unless a turn was invalidated.
func (s *Session) AgentDetailAfter(ctx context.Context, runID, taskID string, after int64) (AgentDetail, error) {
	if !validIndexID(runID) || !validIndexID(taskID) || after < 0 {
		return AgentDetail{}, core.ErrInvalid
	}
	s.mu.Lock()
	sid, scope := s.ID, s.Scope
	s.mu.Unlock()
	var detail AgentDetail
	err := s.e.store.View(ctx, func(r Reader) error {
		row, err := sessionView(r, sid)
		if err != nil {
			return err
		}
		run, err := runHeader(r, runID)
		if err != nil {
			return err
		}
		if row.Scope != scope || run.SessionID != sid || run.ID != runID || run.TaskID == taskID || run.TaskID == "" {
			return core.ErrDenied
		}
		type binding struct {
			ID, ParentID, SessionID, RunID, Scope, InstanceID, Goal string
			Criteria, Children                                      []string
		}
		task, err := get[binding](r, "tasks", taskID)
		if err != nil {
			return err
		}
		if task.ID != taskID || task.SessionID != sid || task.Scope != scope || task.RunID != runID || task.ParentID == "" || task.InstanceID == "" {
			return core.ErrDenied
		}
		parent, err := get[binding](r, "tasks", task.ParentID)
		if err != nil {
			return err
		}
		if parent.ID != task.ParentID || parent.RunID != runID || parent.SessionID != sid || parent.Scope != scope || !slices.Contains(parent.Children, task.InstanceID) {
			return core.ErrDenied
		}
		child, err := get[childRow](r, "instances", task.InstanceID)
		if err != nil {
			return err
		}
		if child.ID != task.InstanceID || child.RunID != runID || child.TaskID != taskID || child.ParentID != parent.ID {
			return core.ErrDenied
		}
		detail = AgentDetail{Run: run, InstanceID: child.ID, Goal: task.Goal, Criteria: task.Criteria, ModelID: child.ModelID}
		if after > run.Cursor {
			return core.ErrCursorExpired
		}
		index, err := activityIndex(r, sid, []string{runID}, taskID, after)
		if err != nil {
			return err
		}
		one := index[runID]
		if one == nil || one.TaskID != run.TaskID {
			return core.ErrDenied
		}
		if after != 0 && slices.ContainsFunc(one.events, func(ev Event) bool { return ev.TaskID == taskID && ev.Kind == "model.superseded" }) {
			index, err = activityIndex(r, sid, []string{runID}, taskID, 0)
			if err != nil {
				return err
			}
			one, detail.Reset = index[runID], true
		}
		if (after == 0 || detail.Reset) && child.PreviousTaskID != "" {
			detail.Messages, _, err = priorAgentHistory(r, sid, scope, child, false)
			if err != nil {
				return err
			}
		}
		superseded := map[string]bool{}
		for _, ev := range one.events {
			if ev.TaskID == taskID && ev.Kind == "model.superseded" {
				superseded[ev.TurnID] = true
			}
		}
		for _, ev := range one.events {
			if ev.TaskID != taskID || ev.RunID != runID || ev.Kind == "agent.finished" || superseded[ev.TurnID] || ev.InstanceID != child.ID {
				continue
			}
			if line, ok := agentLine(ev); ok {
				detail.Messages = append(detail.Messages, line)
			}
		}
		if terminal(child.State) {
			if child.Result.TaskID != taskID || child.Result.InstanceID != child.ID {
				return core.ErrConflict
			}
			detail.Report = &child.Result.Report
		}
		detail.ContextUsage, err = readContextUsage(r, runID, taskID)
		return err
	})
	if err != nil {
		return AgentDetail{}, err
	}
	return detail, nil
}
