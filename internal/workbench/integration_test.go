package workbench

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	o := Options{Dist: t.TempDir(), DataDir: t.TempDir(), Demo: true}
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		if err := os.WriteFile(filepath.Join(o.Dist, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	started := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, o, func(link string) error { started <- link; return nil }) }()
	var link string
	select {
	case err := <-done:
		t.Fatal(err)
	case link = <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if err := Serve(ctx, o, func(string) error { t.Fatal("second instance"); return nil }); err == nil {
		t.Fatal("missing directory lock")
	}
	u, err := url.Parse(link)
	if err != nil || u.Hostname() != "127.0.0.1" || !strings.HasPrefix(u.Fragment, "workbench/") {
		t.Fatal("invalid launch URL")
	}
	token := strings.TrimPrefix(u.Fragment, "workbench/")
	u.Fragment = ""
	client := &http.Client{Timeout: 15 * time.Second}
	res, err := client.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(data) != "index.html" {
		t.Fatal("wrong static asset")
	}
	post := func(op string, q object) *http.Response {
		t.Helper()
		q["op"] = op
		body, _ := json.Marshal(q)
		req, err := http.NewRequestWithContext(ctx, "POST", u.String()+"api/workbench", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		authorize(req, u.Host, token)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	call := func(op string, q object) object {
		t.Helper()
		res := post(op, q)
		defer res.Body.Close()
		var out object
		if json.NewDecoder(res.Body).Decode(&out) != nil || res.StatusCode != 200 {
			t.Fatalf("%s failed %d", op, res.StatusCode)
		}
		return out
	}
	deny := func(op string, q object) {
		t.Helper()
		res := post(op, q)
		res.Body.Close()
		if res.StatusCode < 400 {
			t.Fatalf("%s should be denied", op)
		}
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	a := call("open", object{"root": root, "name": "alpha"})
	id := a["id"]
	b := call("open", object{"root": t.TempDir(), "name": "beta", "projectID": a["projectID"]})
	deny("state", object{"workspaceID": id})
	state := call("bootstrap", object{})
	if _, ok := state["revision"].(float64); !ok || state["sessions"] != nil || state["botMessages"] != nil || state["items"] != nil {
		t.Fatal("bootstrap mixed catalog and session data")
	}
	if len(state["projects"].([]any)) != 1 || len(state["workspaces"].([]any)) != 2 || !strings.Contains(state["model"].(string), "离线演示") {
		t.Fatal("workspace state")
	}
	if call("inspect", object{"workspaceID": id, "action": "read", "path": "sample.txt"})["text"] != "inside" {
		t.Fatal("file content")
	}
	deny("inspect", object{"workspaceID": id, "action": "read", "path": "../sample.txt"})
	deny("terminal", object{"workspaceID": id, "action": "start", "text": "echo denied", "key": rand.Text()})
	s := call("create", object{"workspaceID": id, "title": "direct"})["id"]
	q := object{"workspaceID": id, "sessionID": s, "text": "list", "key": rand.Text()}
	run := call("send", q)["runID"]
	if call("send", q)["runID"] != run {
		t.Fatal("send replay")
	}
	watch := object{"workspaceID": id, "sessionID": s, "runID": run, "after": 0}
	stream := post("watch", watch)
	var first object
	if err := json.NewDecoder(stream.Body).Decode(&first); err != nil {
		t.Fatal(err)
	}
	stream.Body.Close()
	stream = post("watch", watch)
	events, err := io.ReadAll(stream.Body)
	stream.Body.Close()
	if err != nil || !bytes.Contains(events, []byte(`"kind":"run.finished"`)) || !bytes.Contains(events, []byte(`"persistent":true`)) {
		t.Fatal("subscription cancellation lost run")
	}
	m := call("messages", object{"workspaceID": id, "sessionID": s})
	if m["state"] != "Succeeded" || m["runID"] != run {
		t.Fatal("completed run disappeared")
	}
	activity := m["activity"].([]any)
	if len(activity) != 1 || activity[0].(object)["name"] != "list_dir" || activity[0].(object)["state"] != "Succeeded" {
		t.Fatalf("tool receipt missing or duplicated: %v", activity)
	}
	filter := call("bot", object{"key": rand.Text(), "text": "删除 alpha 已结束的会话"})
	if ids, ok := filter["deleteIDs"].([]any); !ok || len(ids) != 1 || ids[0].(object)["sessionID"] != s {
		t.Fatal("finished filter lost completed session")
	}
	raw, _ := json.Marshal(m)
	if !bytes.Contains(raw, []byte("sample.txt")) {
		t.Fatalf("missing tool result %s", raw)
	}
	chat := call("bot", object{"key": rand.Text(), "text": "你好"})
	if !strings.Contains(chat["text"].(string), "离线演示") || len(chat["items"].([]any)) != 0 {
		t.Fatal("ordinary chat dispatched")
	}
	dispatch := call("bot", object{"key": rand.Text(), "text": "@alpha 检查文件\n@beta 检查目录"})
	items := dispatch["items"].([]any)
	if len(items) != 2 {
		t.Fatal("multi dispatch")
	}
	i := items[0].(object)
	if i["runID"] == "" || items[1].(object)["workspaceID"] != b["id"] {
		t.Fatal("missing dispatch")
	}
	direct := object{"workspaceID": id, "sessionID": i["sessionID"], "text": "私人消息", "key": rand.Text()}
	deny("send", direct)
	control := object{"key": rand.Text(), "action": "takeover", "itemID": i["id"], "version": i["version"]}
	call("control", control)
	control["key"] = rand.Text()
	deny("control", control)
	stream = post("watch", object{"workspaceID": id, "sessionID": i["sessionID"], "runID": i["runID"], "after": 0})
	io.Copy(io.Discard, stream.Body)
	stream.Body.Close()
	call("send", direct)
	ts := []object{{"workspaceID": id, "sessionID": s}}
	preview := call("deletePreview", object{"targets": ts})
	confirm := object{"token": preview["token"], "targets": ts}
	deny("deleteConfirm", object{"token": preview["token"], "targets": []object{{"workspaceID": id, "sessionID": i["sessionID"]}}})
	for range 2 {
		if call("deleteConfirm", confirm)["deleted"] != float64(1) {
			t.Fatal("delete confirmation")
		}
	}
	deny("messages", object{"workspaceID": id, "sessionID": s})
}
