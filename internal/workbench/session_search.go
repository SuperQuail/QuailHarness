package workbench

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// Resume inside a workspace index page. Cursor values never grant access.
// The first unreturned visible ID is stable when earlier rows disappear.
type searchCursor struct {
	Workspace, Page, Session string
}

func (c searchCursor) encode() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (h *host) searchSessions(ctx context.Context, q request) (object, error) {
	limit, err := sessionLimit(q.Limit)
	if err != nil || len(q.Before) > 4096 {
		return nil, core.ErrInvalid
	}
	var cursor searchCursor
	if q.Before != "" {
		data, err := base64.RawURLEncoding.Strict().DecodeString(q.Before)
		if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.Workspace == "" || cursor.Session == "" {
			return nil, core.ErrInvalid
		}
	}
	workspaces, err := h.manager.ListWorkspaces(ctx)
	if err != nil {
		return nil, err
	}
	projects, err := h.manager.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(projects))
	for _, project := range projects {
		names[project.ID] = project.Name
	}
	text := strings.ToLower(strings.TrimSpace(q.Text))
	matches := func(s string) bool { return strings.Contains(strings.ToLower(s), text) }
	models, access := h.models(), sessionAccess{h: h}
	rows := make([]object, 0, limit)
	out := object{}
	for _, w := range workspaces {
		if cursor.Workspace != "" && cursor.Workspace != w.ID {
			continue
		}
		address := "本机 · " + w.Root
		if w.Host != "" {
			address = "SSH " + w.Host + " · " + w.Root
		}
		matchWorkspace := matches(names[w.ProjectID]) || matches(w.Name) || matches(address)
		for p := (app.Page{Limit: 200, After: cursor.Page}); ; {
			page, err := h.manager.SessionPage(ctx, w.ID, p)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				out["partial"] = true
				break
			}
			for _, s := range page.Items {
				if s.ID < cursor.Session || !access.visible(ctx, w, s.SessionInfo, s.Run) {
					continue
				}
				if !matchWorkspace && !matches(s.Title) && !matches(access.bindings[target{w.ID, s.ID}].Title) {
					continue
				}
				if len(rows) == limit {
					out["next"] = (searchCursor{w.ID, p.After, s.ID}).encode()
					out["sessions"] = rows
					if access.err != nil {
						out["partial"] = true
					}
					return out, ctx.Err()
				}
				rows = append(rows, models.sessionRow(w.ID, s.SessionInfo, s.Run, s.Verified))
			}
			if page.Next == "" {
				break
			}
			p.After = page.Next
		}
		cursor = searchCursor{}
	}
	if cursor.Workspace != "" {
		return nil, core.ErrInvalid
	}
	if access.err != nil {
		out["partial"] = true
	}
	out["sessions"] = rows
	return out, ctx.Err()
}
