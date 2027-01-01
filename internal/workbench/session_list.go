package workbench

import (
	"context"
	"errors"
	"maps"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

func (m modelCatalog) sessionRow(workspaceID string, s app.SessionInfo, run app.Run, verified bool) object {
	row := object{
		"id": s.ID, "workspaceID": workspaceID, "title": s.Title, "model": m.label(s.ModelID),
		"sessionVersion": s.Version, "verified": verified, "runID": run.ID, "state": run.State,
		"version": run.Version, "cursor": run.Cursor, "waitReason": run.WaitReason, "childConversation": run.ChildConversation,
	}
	if verified && s.HistoryOnly {
		row["historyOnly"] = true
	}
	maps.Copy(row, m.sessionFields(s))
	return row
}

// Read the Bot allowlist only on encountering a project-scoped row, once
// per request. A display binding never authorizes an engine operation.
type sessionAccess struct {
	h        *host
	bindings map[target]bot.Item
	err      error
}

func (a *sessionAccess) load(ctx context.Context) {
	a.bindings = make(map[target]bot.Item)
	if a.err = a.h.waitBot(ctx); a.err != nil {
		return
	}
	var items []bot.Item
	items, a.err = a.h.bot.VisibleItems(ctx)
	for _, item := range items {
		if item.WorkspaceID == "" || item.SessionID == "" || item.ProjectID == "" || item.RunID == "" || item.TaskID == "" || item.State == "Restricted" || item.State == "Deleted" {
			continue
		}
		key := target{item.WorkspaceID, item.SessionID}
		if _, duplicate := a.bindings[key]; duplicate {
			item = bot.Item{} // ambiguous owner, fail closed
		}
		a.bindings[key] = item
	}
}

func (a *sessionAccess) visible(ctx context.Context, w catalog.Workspace, s app.SessionInfo, run app.Run) bool {
	if s.ID == "" || w.ID == "" || w.ProjectID == "" || run.ID != "" && run.SessionID != s.ID {
		return false
	}
	if s.Scope == w.ID {
		return true
	}
	if s.Scope != w.ProjectID || run.ID == "" {
		return false
	}
	if a.bindings == nil {
		a.load(ctx)
	}
	item := a.bindings[target{w.ID, s.ID}]
	// A takeover can add a later run to the same session. If this is still
	// the dispatched run, the original root task must also match.
	return item.ProjectID == s.Scope && (item.RunID != run.ID || item.TaskID == run.TaskID)
}

func sessionLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 200 {
		return 0, core.ErrInvalid
	}
	return limit, nil
}

func (h *host) workspaceSessions(ctx context.Context, q request) (object, error) {
	limit, err := sessionLimit(q.Limit)
	if err != nil || q.WorkspaceID == "" || q.SessionID != "" && q.Before != "" {
		return nil, core.ErrInvalid
	}
	w, err := h.manager.Workspace(ctx, q.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if q.ProjectID != "" && w.ProjectID != q.ProjectID {
		return nil, core.ErrDenied
	}
	models, access := h.models(), sessionAccess{h: h}
	rows := make([]object, 0, limit)
	if q.SessionID != "" {
		s, err := h.manager.SessionSummary(ctx, w.ID, q.SessionID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, err
		}
		if err == nil && s.ID == q.SessionID && access.visible(ctx, w, s.SessionInfo, s.Run) {
			if activeRun(s.Run) {
				h.trackRun(w.ID, s.Run)
			}
			rows = append(rows, models.sessionRow(w.ID, s.SessionInfo, s.Run, s.Verified))
		}
		return object{"sessions": rows}, access.err
	}
	// Count only visible sessions. The last page read cannot contain more
	// rows than the space remaining, so its cursor skips no matches.
	for p := (app.Page{After: q.Before, Limit: limit}); ; {
		page, err := h.manager.SessionPage(ctx, w.ID, p)
		if err != nil {
			return nil, err
		}
		for _, s := range page.Items {
			if access.visible(ctx, w, s.SessionInfo, s.Run) {
				if activeRun(s.Run) {
					h.trackRun(w.ID, s.Run)
				}
				rows = append(rows, models.sessionRow(w.ID, s.SessionInfo, s.Run, s.Verified))
			}
		}
		if access.err != nil {
			return nil, access.err
		}
		if page.Next == "" {
			return object{"sessions": rows}, ctx.Err()
		}
		if len(rows) == limit {
			return object{"sessions": rows, "next": page.Next}, ctx.Err()
		}
		p.After, p.Limit = page.Next, limit-len(rows)
	}
}
