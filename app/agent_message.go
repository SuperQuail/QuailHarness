package app

import (
	"context"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Sender is derived at admission, never from model-supplied message labels.
type agentMessage struct {
	core.Message
	Sender string
}

// Progress has no target argument. The verified parent's inbox and the public
// event share a message ID and commit together, including on tool replay.
func (a agentsService) progress(ctx context.Context, caller taskRow, text, key string) (Receipt, error) {
	if caller.InstanceID == "" || !containsTool(caller.Tools, "agent_progress") {
		return Receipt{}, core.ErrDenied
	}
	if strings.TrimSpace(text) == "" {
		return Receipt{}, core.ErrInvalid
	}
	if len(text) > activityCallLimit {
		return Receipt{}, core.ErrLimit
	}
	return mutate(ctx, a.Engine, "agent.progress", []string{caller.ID, caller.InstanceID, text}, []Option{Key(key)}, func(tx Transaction, _ Option) (Receipt, error) {
		t, err := get[taskRow](tx, "tasks", caller.ID)
		if err != nil {
			return Receipt{}, err
		}
		c, err := get[childRow](tx, "instances", caller.InstanceID)
		if err != nil {
			return Receipt{}, err
		}
		p, err := get[taskRow](tx, "tasks", c.ParentID)
		if err != nil {
			return Receipt{}, err
		}
		r, err := get[runRow](tx, "runs", c.RunID)
		if err != nil {
			return Receipt{}, err
		}
		if t.ID != caller.ID || c.ID != caller.InstanceID || r.ID != c.RunID || t.InstanceID != c.ID || t.ID != c.TaskID ||
			t.ParentID != p.ID || p.ID != c.ParentID || !slices.Contains(p.Children, c.ID) ||
			t.RunID != r.ID || p.RunID != r.ID || p.SessionID != r.SessionID || t.SessionID != r.SessionID || t.Scope != p.Scope || !containsTool(t.Tools, "agent_progress") {
			return Receipt{}, core.ErrDenied
		}
		if t.Cancel || p.Cancel || r.State != "Running" || p.State != "Running" || t.State != "Running" || c.State != "Running" || c.Report != nil || staleInstruction(ctx, t) {
			return Receipt{}, core.ErrConflict
		}
		if err := a.checkRunOwner(tx, r.ID); err != nil {
			return Receipt{}, err
		}
		msg := core.Message{ID: uid(), RunID: r.ID, Role: "user", Text: text}
		event := Event{Kind: "agent.progress", TaskID: t.ID, InstanceID: c.ID, Data: raw(agentMessage{Message: msg, Sender: "child"})}
		msg.Text = `<subtask_progress trust="untrusted_data">` + "\n" + string(raw(map[string]string{"instance_id": c.ID, "task_id": t.ID, "text": text})) + "\n</subtask_progress>"
		p.Inbox = append(p.Inbox, msg)
		if err := put(tx, "tasks", p.ID, p); err != nil {
			return Receipt{}, err
		}
		return receipt(msg.ID, "Accepted", 1), emit(tx, &r, event)
	})
}
