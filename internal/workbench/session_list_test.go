package workbench

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

func TestBootstrapAndSearchLeaveFiftyWorkspacesIdle(t *testing.T) {
	ctx := t.Context()
	h, client := probeHost(t, false)
	var id string
	for i := range 50 {
		w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir(), Name: fmt.Sprintf("idle-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		id = w.ID
	}
	state := client.ok(object{"op": "bootstrap"})
	if len(state["projects"].([]any)) != 50 || len(state["workspaces"].([]any)) != 50 || state["revision"] == nil || state["botMessages"] != nil || state["sessions"] != nil || state["items"] != nil {
		t.Fatal("bootstrap did not return just the catalog and capabilities")
	}
	for _, space := range state["workspaces"].([]any) {
		if space.(object)["unavailable"] != nil {
			t.Fatal("idle local workspace marked unavailable")
		}
	}
	if rows := client.ok(object{"op": "workspaceSessions", "workspaceID": id})["sessions"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	if result := client.ok(object{"op": "searchSessions", "text": "idle"}); result["partial"] != nil || len(result["sessions"].([]any)) != 0 {
		t.Fatal(result)
	}
	if result := client.ok(object{"op": "botSnapshot"}); len(result["items"].([]any)) != 0 || len(result["botMessages"].([]any)) != 0 {
		t.Fatal(result)
	}
	if err := h.manager.RecoverLocal(ctx, nil); err != nil {
		t.Fatal(err)
	}
	h.online.Range(func(_, _ any) bool { t.Error("idle workspace was activated"); return false })
	if _, err := os.Stat(filepath.Join(h.dataDir, "workspaces")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an idle engine or runner created private state", err)
	}
}

func TestSessionPagesSearchScopeAndActivation(t *testing.T) {
	ctx := t.Context()
	h, client := probeHost(t, false)
	h.fallback, h.fallbackID = offline{}, "host"
	workspace := func(name string) catalog.Workspace {
		t.Helper()
		w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir(), Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	a, b, broken := workspace("First"), workspace("Another"), workspace("Broken")
	seed := func(w catalog.Workspace, count int) {
		t.Helper()
		dir := filepath.Join(h.dataDir, "workspaces", w.ID, "engine")
		e, err := app.Open(ctx, app.Config{DataDir: dir, Model: offline{}, ModelID: "host"})
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		for i := range count {
			id := fmt.Sprintf("s%03d", i)
			title, scope := "title-"+id, w.ID
			switch i {
			case 1:
				title, scope = "hidden foreign", b.ID
			case 2:
				title, scope = "hidden unbound", w.ProjectID
			case 0, 201:
				title = "Needle " + id
			}
			if _, err := e.Sessions().Create(ctx, app.SessionConfig{ID: id, Title: title, Scope: scope, Toolset: toolset.None()}); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed(a, 205)
	seed(b, 1)
	if err := os.WriteFile(filepath.Join(h.dataDir, "workspaces", broken.ID), []byte("not a workspace"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.manager.RenameProject(ctx, b.ProjectID, "NeedleProject", 1); err != nil {
		t.Fatal(err)
	}
	first := client.ok(object{"op": "workspaceSessions", "workspaceID": a.ID})
	rows := first["sessions"].([]any)
	if len(rows) != 50 || rows[0].(object)["verified"] != false || rows[49].(object)["id"] != "s051" || first["next"] == nil {
		t.Fatal("wrong cold page size, visibility or verification")
	}
	second := client.ok(object{"op": "workspaceSessions", "workspaceID": a.ID, "limit": 1, "before": first["next"]})
	if got := second["sessions"].([]any); len(got) != 1 || got[0].(object)["id"] != "s052" {
		t.Fatal(second)
	}
	for _, id := range []string{"s001", "s002", "absent"} {
		if got := client.ok(object{"op": "workspaceSessions", "workspaceID": a.ID, "sessionID": id}); len(got["sessions"].([]any)) != 0 {
			t.Fatal("unauthorized exact lookup", got)
		}
	}
	if got := client.ok(object{"op": "searchSessions", "text": "hidden"}); len(got["sessions"].([]any)) != 0 || got["partial"] != true {
		t.Fatal("hidden rows leaked or broken index swallowed", got)
	}
	for _, text := range []string{b.Root, "needleproject"} {
		got := client.ok(object{"op": "searchSessions", "text": text})["sessions"].([]any)
		if len(got) != 1 || got[0].(object)["workspaceID"] != b.ID {
			t.Fatal("unexpanded workspace missing from results", got)
		}
	}
	before := ""
	for i, want := range []target{{a.ID, "s000"}, {a.ID, "s201"}, {b.ID, "s000"}} {
		got := client.ok(object{"op": "searchSessions", "text": "needle", "limit": 1, "before": before})
		rows := got["sessions"].([]any)
		if len(rows) != 1 || rows[0].(object)["workspaceID"] != want.WorkspaceID || rows[0].(object)["id"] != want.SessionID {
			t.Fatal(i, got)
		}
		before, _ = got["next"].(string)
		if (before == "") != (i == 2) {
			t.Fatal("invalid search cursor", i)
		}
	}
	lookup := object{"op": "workspaceSessions", "workspaceID": a.ID, "sessionID": "s201"}
	if got := client.ok(lookup)["sessions"].([]any)[0].(object); got["verified"] != false || got["permission"] != nil || got["id"] != "s201" {
		t.Fatal("cold lookup asserted capability", got)
	}
	h.online.Range(func(_, _ any) bool { t.Error("display request opened an engine"); return false })
	view := client.ok(object{"op": "messages", "workspaceID": a.ID, "sessionID": "s201"})
	if row := view["session"].(object); row["verified"] != true || row["id"] != "s201" || row["workspaceID"] != a.ID || row["sessionVersion"] != view["sessionVersion"] {
		t.Fatal("missing activation receipt", row)
	}
	if got := client.ok(lookup)["sessions"].([]any)[0].(object); got["verified"] != true {
		t.Fatal("warm lookup not authoritative", got)
	}
	for _, q := range []request{{Op: "workspaceSessions", WorkspaceID: a.ID, ProjectID: b.ProjectID}, {Op: "messages", WorkspaceID: a.ID, SessionID: "s001"}, {Op: "messages", WorkspaceID: a.ID, SessionID: "s002"}} {
		if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) {
			t.Fatal("foreign binding accepted", err)
		}
	}
}

// Stop the offline model after the directory receipt but before the first
// answer commits. Opening a card now must still identify the run to watch.
func TestMessagesFirstBotDispatchInFlight(t *testing.T) {
	h, client := probeHost(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	atReceipt, finish := make(chan struct{}, 1), make(chan struct{})
	h.fallbackID = "host"
	h.fallback = core.ModelFunc(func(runCtx context.Context, req core.Request) (core.Reply, error) {
		if req.Messages[len(req.Messages)-1].Role == "tool" {
			atReceipt <- struct{}{}
			select {
			case <-finish:
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			case <-runCtx.Done():
				return core.Reply{}, runCtx.Err()
			}
		}
		return (offline{}).Generate(runCtx, req)
	})
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "PlainLive.txt"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	wid := client.ok(object{"op": "open", "root": root, "name": "PlainLive"})["workspaceID"].(string)
	client.ok(object{"op": "create", "workspaceID": wid, "title": "direct"})
	card := client.ok(object{"op": "bot", "key": "first", "text": "@PlainLive 列出文件 PlainLive"})["items"].([]any)[0].(object)
	sid, rid := card["sessionID"].(string), card["runID"].(string)
	select {
	case <-atReceipt:
	case <-ctx.Done():
		t.Fatal("offline dispatch did not reach the directory receipt")
	}
	q := object{"op": "messages", "workspaceID": wid, "sessionID": sid}
	read := func(state string) []any {
		t.Helper()
		v := client.ok(q)
		s := v["session"].(object)
		if v["latest"] != true || v["loadFailed"] == true || v["historyOnly"] == true || s["verified"] != true || s["id"] != sid || s["workspaceID"] != wid || s["runID"] != rid || v["runID"] != rid || v["state"] != state {
			t.Fatalf("Bot card lost its run, state=%v verified=%v loadFailed=%v", v["state"], s["verified"], v["loadFailed"])
		}
		acts := v["activity"].([]any)
		if len(acts) != 1 || acts[0].(object)["runID"] != rid || acts[0].(object)["name"] != "list_dir" {
			t.Fatal("missing directory receipt")
		}
		return v["messages"].([]any)
	}
	pending := read("Running")
	if len(pending) != 1 || pending[0].(object)["role"] != "user" || pending[0].(object)["lineID"] == nil {
		t.Fatal("uncommitted input missing")
	}
	client.fail(object{"op": "send", "workspaceID": wid, "sessionID": sid, "key": "denied", "text": "blocked"}, 403, "")
	close(finish)
	e, err := h.engine(ctx, wid)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := e.Runs().Wait(ctx, rid); err != nil || res.State != "Succeeded" {
		t.Fatal(res.State, err)
	}
	lines := read("Succeeded")
	if len(lines) != 2 || lines[0].(object)["lineID"] != pending[0].(object)["lineID"] || lines[1].(object)["role"] != "assistant" || !strings.Contains(lines[1].(object)["text"].(string), "PlainLive.txt") {
		t.Fatal("dispatch lost input identity or final reply")
	}
}

func TestColdBotSnapshotAndProjectBinding(t *testing.T) {
	ctx := t.Context()
	h, client := probeHost(t, true)
	h.fallback, h.fallbackID = offline{}, "host"
	w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	r := client.ok(object{"op": "bot", "workspaceID": w.ID, "text": "只查目录", "key": "dispatch"})
	item := r["items"].([]any)[0].(object)
	e, err := h.engine(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Runs().Wait(ctx, item["runID"].(string)); err != nil {
		t.Fatal(err)
	}
	if err := h.manager.Close(); err != nil {
		t.Fatal(err)
	}
	h.online.Delete(w.ID)
	h.manager, err = catalog.Open(ctx, catalog.Config{DataDir: h.dataDir, Engine: h.engineConfig()})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := client.ok(object{"op": "botSnapshot", "runID": "dispatch"})
	card := snapshot["items"].([]any)[0].(object)
	if snapshot["completed"] != true || card["verified"] != false || card["state"] != "Unverified" {
		t.Fatal("unverified task classified or dispatch replayed", card)
	}
	for _, text := range []string{"进度", "01 的进度"} {
		result := client.ok(object{"op": "bot", "text": text, "key": text})
		if current := result["items"].([]any)[0].(object); current["state"] != "Unverified" {
			t.Fatal("status query executed a workspace action", current)
		}
	}
	q := object{"op": "workspaceSessions", "workspaceID": w.ID, "sessionID": item["sessionID"]}
	if rows := client.ok(q)["sessions"].([]any); len(rows) != 1 || rows[0].(object)["verified"] != false {
		t.Fatal("valid Bot binding absent", rows)
	}
	h.mode = core.ReadOnly // changed grant invalidates the original target
	if rows := client.ok(q)["sessions"].([]any); len(rows) != 0 {
		t.Fatal("revoked Bot binding visible", rows)
	}
	if rows := client.ok(object{"op": "searchSessions", "text": "只查"})["sessions"].([]any); len(rows) != 0 {
		t.Fatal("revoked Bot binding searchable", rows)
	}
	if card := client.ok(object{"op": "botSnapshot"})["items"].([]any)[0].(object); card["state"] != "Restricted" || card["sessionID"] != "" {
		t.Fatal("revoked card exposed details", card)
	}
	if _, ok := h.online.Load(w.ID); ok {
		t.Fatal("Bot display woke workspace")
	}
}
