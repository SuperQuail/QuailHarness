package workbench

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io/fs"
	"strings"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/core"
)

type fileSearcher interface {
	SearchFiles(context.Context, core.ToolContext, string) (core.FileSearchResult, error)
}

func inspectFileSearch(ctx context.Context, r core.Runner, root, query string) (object, error) {
	searcher, ok := r.(fileSearcher)
	if !ok {
		return nil, core.ErrUnsupported
	}
	page, err := searcher.SearchFiles(ctx, core.ToolContext{Root: root, Mode: core.ReadOnly}, query)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	items := make([]string, 0, min(len(page.Items), core.FileSearchLimit))
	for _, name := range page.Items {
		if len(items) == core.FileSearchLimit {
			page.Truncated = true
			break
		}
		if validFileReferencePath(name) {
			items = append(items, name)
		}
	}
	return object{"items": items, "truncated": page.Truncated}, nil
}

func inspectFiles(ctx context.Context, q request, r core.Runner, tc core.ToolContext) (object, error) {
	if q.Action == "list" && q.Path == "" {
		q.Path = "."
	}
	// Use the same slash-separated relative names on either side of SSH.
	if !fs.ValidPath(q.Path) || strings.ContainsAny(q.Path, "\\:\x00") {
		return nil, core.ErrDenied
	}
	name := "read_file"
	args := object{"path": q.Path}
	if q.Action == "list" {
		name = "list_dir"
		args["depth"] = 1
		if q.Token != "" {
			args["cursor"] = q.Token
		}
	}
	def, _ := core.BuiltinTool(name)
	data, _ := json.Marshal(args)
	tc.Call = core.ToolCall{Tool: def.Ref, Args: data}
	raw, err := r.Run(ctx, tc)
	if err != nil {
		return nil, err
	}
	var result struct {
		Content, Next string
		Items         []struct {
			Path      string `json:"path"`
			Directory bool   `json:"directory"`
		}
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if q.Action == "list" {
		return object{"items": result.Items, "next": result.Next}, nil
	}
	return object{"text": result.Content}, nil
}

func (h *host) snapshotOwner(ctx context.Context, e *app.Engine, q request) (bot.Item, error) {
	if err := h.waitBot(ctx); err != nil {
		return bot.Item{}, err
	}
	items, err := h.bot.List(context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{q.WorkspaceID: e}))
	if err != nil {
		return bot.Item{}, err
	}
	for _, item := range items {
		if item.WorkspaceID == q.WorkspaceID && item.SessionID == q.SessionID &&
			item.Owner == "user" && item.Mode == core.WorkspaceWrite && item.RunID != "" &&
			item.State != "Unavailable" && item.State != "Deleted" {
			return item, nil
		}
	}
	return bot.Item{}, core.ErrDenied
}

// Each workspace keeps only its latest pending restore confirmation.
type restorePreview struct {
	session, checkpoint, current, token string
	engine                              *app.Engine
	ownerVersion                        int64
	expires                             time.Time
}

func (h *host) inspectSnapshots(ctx context.Context, q request) (object, error) {
	if q.SessionID == "" || q.Action != "snapshots" && !h.allowsWrite() {
		return nil, core.ErrDenied
	}
	e, err := h.engine(ctx, q.WorkspaceID)
	if err != nil {
		return nil, err
	}
	s, err := e.Sessions().Get(ctx, q.SessionID)
	if err != nil {
		return nil, err
	}
	if s.HistoryOnly && q.Action != "snapshots" {
		return nil, app.ErrHistoryOnly
	}
	scope := app.RollbackRequest{SessionID: q.SessionID}
	var version int64
	if s.Scope != q.WorkspaceID && q.Action != "snapshots" {
		// Keep ownership stable from the fresh check through the file operation.
		h.ownership.RLock()
		defer h.ownership.RUnlock()
		live, err := h.snapshotOwner(ctx, e, q)
		if err != nil || live.ProjectID != s.Scope {
			return nil, core.ErrDenied
		}
		version = live.Version
	}
	switch q.Action {
	case "snapshots":
		rows, err := e.FileCheckpoints(ctx, scope)
		if err != nil {
			return nil, err
		}
		items := make([]object, 0, len(rows))
		for _, row := range rows {
			items = append(items, object{"key": row.ID, "label": row.Label, "source": row.Source, "createdAt": row.CreatedAt})
		}
		return object{"items": items, "writable": h.allowsWrite() && !s.HistoryOnly}, nil
	case "snapshot":
		cp, err := e.SaveFileCheckpoint(ctx, scope, strings.TrimSpace(q.Text))
		return object{"key": cp.ID}, err
	case "previewRestore":
		plan, err := e.PreviewFileRestore(ctx, scope, q.Key)
		if err != nil {
			return nil, err
		}
		changes := make([]object, 0, len(plan.Changes))
		for _, c := range plan.Changes {
			changes = append(changes, object{"path": c.Path, "kind": c.Kind})
		}
		p := &restorePreview{session: q.SessionID, checkpoint: q.Key, current: plan.Current, token: rand.Text(), engine: e, ownerVersion: version, expires: time.Now().Add(5 * time.Minute)}
		h.restores.Store(q.WorkspaceID, p)
		return object{"changes": changes, "token": p.token}, nil
	case "restore":
		value, _ := h.restores.Load(q.WorkspaceID)
		p, ok := value.(*restorePreview)
		if !ok || p.token != q.Token || p.session != q.SessionID || p.checkpoint != q.Key || p.engine != e || p.ownerVersion != version || time.Now().After(p.expires) || !h.restores.CompareAndDelete(q.WorkspaceID, p) {
			return nil, core.ErrDenied
		}
		backup, err := e.RestoreFileCheckpoint(ctx, scope, q.Key, p.current)
		return object{"key": backup.ID}, err
	}
	return nil, core.ErrInvalid
}
