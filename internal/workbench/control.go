package workbench

import (
	"context"
	"strings"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

// Serialize ownership changes with direct mutations on the same item. The
// service and App still enforce their own item and run versions respectively.
func (h *host) control(ctx context.Context, q request) (object, error) {
	if q.Action == "takeover" || q.Action == "handback" {
		h.ownership.Lock()
		defer h.ownership.Unlock()
	}
	i, err := h.bot.Control(ctx, bot.Control{ItemID: q.ItemID, Version: q.Version, Action: q.Action, Text: q.Text, Key: q.Key, RunID: q.RunID})
	if err != nil {
		return nil, err
	}
	return items([]bot.Item{i})[0], nil
}
func (h *host) direct(ctx context.Context, e *app.Engine, q request) (object, error) {
	if strings.TrimSpace(q.Key) == "" {
		return nil, core.ErrInvalid
	}
	var runVersion int64
	if q.Op == "runControl" {
		r, err := e.Runs().Status(ctx, q.RunID)
		if err != nil {
			return nil, err
		}
		if q.SessionID != "" && q.SessionID != r.SessionID {
			return nil, core.ErrDenied
		}
		if r.ChildConversation && (len(q.Attachments) > 0 || len(q.FileReferences) > 0) {
			return nil, core.ErrDenied
		}
		q.SessionID = r.SessionID
		runVersion = r.Version
	}
	s, err := e.Sessions().Get(ctx, q.SessionID)
	if err != nil {
		return nil, err
	}
	if s.HistoryOnly {
		return nil, app.ErrHistoryOnly
	}
	if len(q.FileReferences) != 0 && (s.ReferenceMode == catalog.ReferenceFresh || s.Scope != q.WorkspaceID ||
		q.Op != "send" && !(q.Op == "runControl" && q.Action == "append")) {
		return nil, core.ErrDenied
	}
	// Bot dispatch sessions use project scope. Unknown or hidden bindings must
	// never fall through to an ordinary user session.
	if s.Scope != q.WorkspaceID {
		if err := h.waitBot(ctx); err != nil {
			return nil, err
		}
		h.ownership.RLock()
		defer h.ownership.RUnlock()
		// Never resolve unrelated targets while checking this session's owner.
		list, err := h.bot.List(context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{q.WorkspaceID: e}))
		if err != nil {
			return nil, err
		}
		owned := false
		for _, i := range list {
			if i.WorkspaceID == q.WorkspaceID && i.SessionID == q.SessionID && i.Owner == "user" &&
				i.ProjectID == s.Scope && i.State != "Unavailable" && i.State != "Deleted" {
				owned = true
				break
			}
		}
		if !owned {
			return nil, core.ErrDenied
		}
	} else if q.Op == "agentControl" {
		if err := s.CheckManual(ctx, q.WorkspaceID); err != nil {
			return nil, err
		}
	}
	// Send enqueues a run. Reject revoked destinations before appending its
	// user message or attachments, then check again at model dispatch.
	if h.manager != nil && sshDispatch(q) {
		if c := h.manager.Connection(q.WorkspaceID); c.Epoch > 0 {
			w, err := h.available(ctx, q.WorkspaceID)
			if err != nil {
				return nil, err
			}
			if err = h.authorizeSSHRoute(w, c.Epoch, s.ModelID); err != nil {
				return nil, err
			}
		}
	}
	changed := func() {
		h.publish(stateChange{kind: "run.changed", workspaceID: q.WorkspaceID, sessionID: s.ID})
		h.trackRun(q.WorkspaceID, app.Run{SessionID: s.ID})
	}
	if q.Op == "agentControl" {
		result, err := agentControl(ctx, e, s, q)
		if err == nil {
			changed()
		}
		return result, err
	}
	key := app.Key("workbench/" + q.Key)
	if q.Op == "send" {
		// Session.Send checks its handle version in the transaction. Adding a
		// fresh Expect on replay would change the stored key fingerprint.
		opts := []app.Option{key}
		if q.Version != 0 {
			opts = append(opts, app.Expect(q.Version))
		}
		// Only a newly admitted send advances this handle. Replays return the old run.
		before := s.Version
		var r app.Run
		if len(q.Attachments) > 0 || len(q.FileReferences) > 0 {
			r, err = h.sendAttachments(ctx, e, s, q, opts)
		} else {
			r, err = s.Send(ctx, q.Text, opts...)
		}
		if err == nil && s.Version > before {
			h.titleSession(s, q, r.ID, before)
			changed()
		}
		// Active work only accepts versioned runControl append.
		return object{"runID": r.ID}, err
	}
	opts := []app.Option{key, app.Expect(q.Version)}
	runs := e.Runs()
	switch q.Action {
	case "cancel":
		_, err = runs.Cancel(ctx, q.RunID, q.Text, opts...)
	case "append":
		if len(q.Attachments) == 0 && len(q.FileReferences) == 0 {
			_, err = runs.Append(ctx, q.RunID, q.Text, opts...)
		} else {
			err = h.appendAttachments(ctx, s, q, runVersion, opts)
		}
	default:
		err = core.ErrInvalid
	}
	if err == nil {
		changed()
	}
	return object{"runID": q.RunID}, err
}
func (h *host) approval(ctx context.Context, e *app.Engine, q request) (object, error) {
	a, err := e.Approvals().Get(ctx, q.ApprovalID)
	if err != nil {
		return nil, err
	}
	// Resolve the binding from the stored approval, never a display row or
	// client-supplied session. Child tasks belong to their parent run.
	task, err := e.Tasks().Get(ctx, a.TaskID)
	if err != nil {
		return nil, err
	}
	run, err := e.Runs().Status(ctx, task.RunID)
	if err != nil {
		return nil, err
	}
	if q.RunID != "" && q.RunID != run.ID || q.SessionID != "" && q.SessionID != run.SessionID {
		return nil, core.ErrDenied
	}
	q.SessionID = run.SessionID
	if _, err := h.activitySession(ctx, e, q); err != nil {
		return nil, err
	}
	if q.Op == "approvalInfo" {
		info := object{"applicant": a.Applicant, "node": a.NodeID, "root": a.Root, "purpose": a.Purpose, "risk": a.Risk, "command": a.Command, "args": a.Arguments, "paths": a.Paths, "diff": a.Diff, "recipient": a.Recipient, "version": a.Version, "escalated": a.WorkspaceEscalation, "externalRead": a.ExternalRead}
		if !a.ExpiresAt.IsZero() {
			info["expiresAt"] = a.ExpiresAt
		}
		return info, nil
	}
	if a.Expired(time.Now()) {
		return nil, app.ErrApprovalExpired
	}
	choice := core.Choice(q.Decision)
	if choice != core.AllowOnce && choice != core.Deny && !(choice == core.AllowSessionRead && a.ExternalRead) || q.Key == "" || q.Version != 0 && q.Version != a.Version {
		return nil, core.ErrInvalid
	}
	_, err = e.Approvals().Resolve(ctx, app.Resolution{ApprovalID: a.ID, Choice: choice}, app.Key("workbench/approval/"+q.Key), app.Expect(a.Version))
	if err == nil {
		h.publish(stateChange{kind: "approval.changed", workspaceID: q.WorkspaceID, sessionID: run.SessionID})
		h.trackRun(q.WorkspaceID, run)
	}
	return nil, err
}
