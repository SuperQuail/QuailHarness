package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

// Use one real SQLite/JSONL workspace. A session pinned to a removed tool
// must not prevent normal conversations from running or hide a damaged one.
func TestDesktopSessionHistoryLevels(t *testing.T) {
	ctx := t.Context()
	h, _ := probeHost(t, true)
	w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.dataDir, "workspaces", w.ID, "engine")
	reg := core.NewToolRegistry()
	err = reg.Register(core.ToolDef{Ref: core.ToolRef{Name: "retired", Version: "1"}, Description: "Previous host tool", Schema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (json.RawMessage, error) {
			t.Error("old tool executed")
			return nil, core.ErrDenied
		})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		calls.Add(1)
		return core.Reply{Text: "saved answer", ReasoningSummary: "prior summary"}, nil
	})
	h.fallback, h.fallbackID = model, "host"
	st, err := app.OpenSQLite(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := app.Open(ctx, app.Config{Store: st, Model: model, Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"current", "retired", "corrupt"} {
		c := app.SessionConfig{ID: id, Scope: w.ID, Title: id}
		if id != "retired" {
			c.Toolset = toolset.None()
		}
		s, err := seed.Sessions().Create(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := s.Chat(ctx, id); err != nil || v.State != "Succeeded" {
			t.Fatal(v, err)
		}
	}
	var head struct{ Project, Generation string }
	if err = st.View(ctx, func(r app.Reader) error {
		body, err := r.Get("transcripts", "corrupt")
		if err != nil {
			return err
		}
		return json.Unmarshal(body, &head)
	}); err != nil {
		t.Fatal(err)
	}
	if err = seed.Close(); err != nil {
		t.Fatal(err)
	}
	if err = st.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Truncate(filepath.Join(dir, "projects", head.Project, head.Generation+".jsonl"), 1); err != nil {
		t.Fatal(err)
	}
	state, err := h.bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	page, err := h.workspaceSessions(ctx, request{WorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	list := page["sessions"].([]object)
	if len(list) != 3 || state["workspaces"].([]object)[0]["unavailable"] != nil {
		t.Fatal(state)
	}
	for _, row := range list {
		id := row["id"].(string)
		if row["verified"] != false || row["historyOnly"] != nil {
			t.Fatal("cold index decided session capability", row)
		}
		v, err := h.call(ctx, request{Op: "messages", WorkspaceID: w.ID, SessionID: id}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if v["loadFailed"] != true {
			row = v["session"].(object)
			if row["id"] != id || row["workspaceID"] != w.ID || row["verified"] != true {
				t.Fatal("activation did not return an authoritative session", row)
			}
		}
		lines := v["messages"].([]object)
		switch id {
		case "retired":
			if row["historyOnly"] != true || v["historyOnly"] != true || len(lines) != 2 || lines[1]["text"] != "saved answer" || len(v["activity"].([]object)) != 1 {
				t.Fatal(v)
			}
			q := request{Op: "messages", WorkspaceID: w.ID, SessionID: id, Limit: 1}
			for i := range 2 {
				part, err := h.call(ctx, q, nil)
				if err != nil || part["historyOnly"] != true || part["loadFailed"] == true || part["latest"] != (i == 0) || part["session"].(object)["verified"] != (i == 0) || part["approvalID"] != nil || part["runID"] != "" || len(part["messages"].([]object)) != 1 || part["messages"].([]object)[0]["lineID"] != lines[1-i]["lineID"] {
					t.Fatal("history-only window", i, part, err)
				}
				q.Before, _ = part["previous"].(string)
				if (q.Before != "") != (i == 0) {
					t.Fatal("unexpected history cursor")
				}
			}
			_, err = h.call(ctx, request{Op: "send", WorkspaceID: w.ID, SessionID: id, Text: "blocked", Key: "blocked"}, nil)
			if !errors.Is(err, app.ErrHistoryOnly) {
				t.Fatal(err)
			}
		case "corrupt":
			if v["loadFailed"] != true || len(lines) != 0 {
				t.Fatal(v)
			}
		case "current":
			if row["historyOnly"] != nil || v["historyOnly"] != nil || len(lines) != 2 {
				t.Fatal(v)
			}
		default:
			t.Fatal(id)
		}
	}
	if calls.Load() != 3 {
		t.Fatal("viewing history called the model")
	}
	reply, err := h.call(ctx, request{Op: "send", WorkspaceID: w.ID, SessionID: "current", Text: "continue", Key: "continue"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := h.engine(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := engine.Runs().Wait(ctx, reply["runID"].(string)); err != nil || result.State != "Succeeded" || calls.Load() != 4 {
		t.Fatal(result.State, calls.Load(), err)
	}
	// A missing tool prevents sending, not managing the history. A manual
	// rename invalidates the preview and must not restore execution rights.
	targets := []target{{w.ID, "retired"}}
	p, err := h.preview(ctx, targets)
	if err != nil || p["items"].([]object)[0]["eligible"] != true {
		t.Fatal(p, err)
	}
	q := request{Op: "renameSession", WorkspaceID: w.ID, SessionID: "retired", Version: 2, Name: "旧版会话"}
	if _, err := h.call(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	r, err := h.confirm(ctx, request{Token: p["token"].(string), Targets: targets})
	if err != nil || r["deleted"] != 0 || r["skipped"] != 1 || r["skippedItems"].([]object)[0]["reason"] != "changed" {
		t.Fatal(r, err)
	}
	old, err := engine.Sessions().Get(ctx, "retired")
	if err != nil || !old.HistoryOnly || old.Title != q.Name {
		t.Fatal(old, err)
	}
	p, err = h.preview(ctx, targets)
	if err != nil {
		t.Fatal(err)
	}
	r, err = h.confirm(ctx, request{Token: p["token"].(string), Targets: targets})
	if err != nil || r["deleted"] != 1 || r["removed"].([]target)[0] != targets[0] || r["skipped"] != 0 {
		t.Fatal(r, err)
	}
	if _, err := engine.Sessions().Get(ctx, "retired"); !errors.Is(err, core.ErrNotFound) || calls.Load() != 4 {
		t.Fatal(err, calls.Load())
	}
}
