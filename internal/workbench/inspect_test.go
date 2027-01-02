package workbench

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/app/toolset"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func TestInspectGitDiffPath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	ctx, root := t.Context(), t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = root, startupEnv(root)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(text string) {
		t.Helper()
		for _, path := range []string{"a[1].txt", "a1.txt"} {
			if err := os.WriteFile(filepath.Join(root, path), []byte(text+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	git("init", "--quiet", "--template=")
	write("index")
	git("add", ".")
	write("working")
	h, _ := probeHost(t, true)
	w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	for action, want := range map[string]string{"diff": "+working", "staged": "+index"} {
		for _, path := range []string{"a[1].txt", ""} {
			out, err := h.runner(ctx, request{Op: "inspect", WorkspaceID: w.ID, Action: action, Path: path})
			text, _ := out["text"].(string)
			if err != nil || !strings.Contains(text, want) || !strings.Contains(text, "a[1].txt") || strings.Contains(text, "a1.txt") != (path == "") {
				t.Fatalf("%s path %q: %v: %s", action, path, err, text)
			}
		}
	}
}

func TestInspectSessionRestore(t *testing.T) {
	ctx := t.Context()
	data, root := t.TempDir(), t.TempDir()
	lm, _, _, err := model(true)
	if err != nil {
		t.Fatal(err)
	}
	h := &host{mode: core.WorkspaceWrite, demo: true, fallback: lm, fallbackID: "host"}
	m, err := catalog.Open(ctx, catalog.Config{DataDir: data, Engine: app.Config{Model: lm, Mode: core.WorkspaceWrite, Toolset: toolset.Coding(), SessionDefaults: h.sessionDefaults}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h.manager = m
	store, err := settings.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	h.setSettings(store)
	h.bot, err = bot.Open(ctx, bot.Config{DataDir: data, Model: lm, Targets: h.targets, Engine: h.engine})
	if err != nil {
		t.Fatal(err)
	}
	defer h.bot.Close()
	call := func(q request) object {
		t.Helper()
		out, err := h.call(ctx, q, nil)
		if err != nil {
			t.Fatalf("%s %s: %v", q.Op, q.Action, err)
		}
		return out
	}
	deny := func(q request) {
		t.Helper()
		if _, err := h.call(ctx, q, nil); err == nil {
			t.Fatalf("accepted %+v", q)
		}
	}
	open := func(path, name string) string {
		return call(request{Op: "open", Root: path, Name: name})["id"].(string)
	}
	create := func(id string) string {
		return call(request{Op: "create", WorkspaceID: id, Title: "session"})["id"].(string)
	}
	id, other := open(root, "first"), open(t.TempDir(), "second")
	sid, sibling, foreign := create(id), create(id), create(other)
	file := filepath.Join(root, "test.txt")
	write := func(text string) {
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(text string) {
		t.Helper()
		if got := call(request{Op: "inspect", WorkspaceID: id, Action: "read", Path: "test.txt"})["text"]; got != text {
			t.Fatalf("got %v, want %s", got, text)
		}
	}
	write("original")
	out := call(request{Op: "inspect", WorkspaceID: id, Action: "list"})
	b, _ := json.Marshal(out)
	if !strings.Contains(string(b), `"path":"test.txt"`) {
		t.Fatal(string(b))
	}
	for _, path := range []string{file, "/etc/hosts", "C:/temp", "../test.txt", `..\test.txt`} {
		for _, action := range []string{"read", "list"} {
			deny(request{Op: "inspect", WorkspaceID: id, Action: action, Path: path})
		}
	}
	q := request{Op: "inspect", WorkspaceID: id, Action: "snapshot", Text: "manual"}
	deny(q)
	q.SessionID = sid
	q.Key = call(q)["key"].(string)
	q.Action = "snapshots"
	if rows := call(q)["items"].([]object); len(rows) != 1 || rows[0]["key"] != q.Key || rows[0]["label"] != "manual" {
		t.Fatal(rows)
	}
	q.SessionID = sibling
	if len(call(q)["items"].([]object)) != 0 {
		t.Fatal("cross-session listing")
	}
	q.Action = "previewRestore"
	deny(q)
	write("edited")
	q.SessionID = sid
	preview := call(q)
	changes := preview["changes"].([]object)
	if len(changes) != 1 || changes[0]["path"] != "test.txt" || changes[0]["kind"] != "modify" {
		t.Fatal(changes)
	}
	check("edited")
	q.Action = "restore"
	deny(q)
	q.Token = preview["token"].(string)
	wrong := q
	wrong.SessionID = sibling
	deny(wrong)
	wrong.WorkspaceID, wrong.SessionID = other, foreign
	deny(wrong)
	wrong.Action = "previewRestore"
	deny(wrong)
	h.mode = core.ReadOnly
	for _, action := range []string{"snapshot", "previewRestore", "restore"} {
		wrong = q
		wrong.Action = action
		deny(wrong)
	}
	h.mode = core.WorkspaceWrite
	write("newer")
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("stale restore: %v", err)
	}
	check("newer")
	q.Action = "previewRestore"
	q.Token = call(q)["token"].(string)
	q.Action = "restore"
	backup := call(q)["key"]
	deny(q)
	check("original")
	q.Action = "snapshots"
	if rows := call(q)["items"].([]object); len(rows) != 2 || rows[0]["key"] != backup || rows[0]["source"] != "before_restore" {
		t.Fatal(rows)
	}
	result := call(request{Op: "bot", Key: "inspect-owner", WorkspaceID: id, Text: "检查文件"})
	item := result["items"].([]object)[0]
	q.SessionID = item["sessionID"].(string)
	q.Action = "snapshot"
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("bot owned: %v", err)
	}
	control := func(action, key string) {
		item = call(request{Op: "control", Action: action, Key: key, ItemID: item["id"].(string), Version: item["version"].(int64)})
	}
	e, err := h.engine(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Runs().Wait(ctx, item["runID"].(string)); err != nil {
		t.Fatal(err)
	}
	control("takeover", "first-owner")
	q.Key = call(q)["key"].(string)
	write("after takeover")
	q.Action = "previewRestore"
	q.Token = call(q)["token"].(string)
	q.Action = "restore"
	control("handback", "return-owner")
	deny(q)
	check("after takeover")
	control("takeover", "second-owner")
	deny(q)
	check("after takeover")
	q.Action = "previewRestore"
	q.Token = call(q)["token"].(string)
	q.Action = "restore"
	call(q)
	check("original")
}
