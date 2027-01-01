package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
	"github.com/superquail/quailharness/internal/settings"
)

// Exercise a single remote session through the host, real model adapter and
// persisted task events. Only the provider and the SSH transport are fakes.
func TestSSHGrantTodoAndUsage(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	h, p, peers := reviewSSHHost(t)
	var requests atomic.Int32
	first, second := newSSHBarrier(t), newSSHBarrier(t)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string
			Tools []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "remote-a" || r.URL.Path != "/v1/chat/completions" {
			t.Error("unexpected model destination", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tools := map[string]bool{}
		for _, tool := range body.Tools {
			tools[tool.Function.Name] = true
		}
		if !tools["todo_list"] || !tools["todo_write"] || !tools["read_file"] || tools["write_file"] || tools["exec_command"] {
			t.Error("unexpected read-only tool set", tools)
		}
		w.Header().Set("Content-Type", "application/json")
		switch requests.Add(1) {
		case 1:
			if first.pause(r.Context()) != nil {
				return
			}
			const args = `{"expected_version":0,"items":[{"id":"a","text":"Read","status":"completed"},{"id":"b","text":"Review","status":"in_progress"},{"id":"c","text":"Report","status":"pending"}]}`
			call := object{"type": "function", "id": "plan", "function": object{"name": "todo_write", "arguments": args}}
			message := object{"role": "assistant", "tool_calls": []object{call}}
			_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": message, "finish_reason": "tool_calls"}}, "usage": object{"prompt_tokens": 15000, "completion_tokens": 30}})
		case 2:
			if second.pause(r.Context()) == nil {
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":22000,"completion_tokens":1}}`))
			}
		default:
			t.Error("unexpected redispatch")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer provider.Close()
	defer first.resume()
	defer second.resume()
	savePolicy(t, h, func(d *settings.Document) {
		model := &d.Catalog.Providers[0].Models[0]
		window, output := 128000, 32000
		model.Context, model.Output = &window, &output
		d.Catalog.Providers[0].URL = provider.URL + "/v1"
	})
	id := p.ok(object{"op": "open", "host": "dev", "root": "/srv/check", "permission": "read", "decision": "confirm"})["id"].(string)
	pin := h.models().selected
	grant := p.ok(reviewGrant(id, reviewAccess(p, id), pin))
	sid := p.ok(object{"op": "create", "workspaceID": id, "title": "remote"})["id"].(string)
	revoked := p.ok(reviewGrant(id, grant))
	if status, _ := p.post(reviewGrant(id, grant, pin)); status != 409 {
		t.Fatal("same-epoch grant replay", status)
	}
	send := object{"op": "send", "workspaceID": id, "sessionID": sid, "text": "prepare a checklist", "key": "blocked"}
	p.fail(send, 403, "授权当前模型目标")
	if requests.Load() != 0 {
		t.Fatal("revoked route reached provider")
	}
	fresh := p.ok(reviewGrant(id, revoked, pin))
	send["key"] = "approved"
	rid := p.ok(send)["runID"].(string)
	read := object{"op": "messages", "workspaceID": id, "sessionID": sid}
	first.wait(t)
	head := p.ok(read)
	cursor := int64(head["cursor"].(float64))
	first.resume()
	second.wait(t)
	mid := p.ok(read)
	plan, _ := mid["todoPlan"].(object)
	items, _ := plan["items"].([]any)
	usage, _ := mid["contextUsage"].(object)
	if mid["state"] != "Running" || plan["version"] != float64(1) || len(items) != 3 || usage["version"] != float64(3) || usage["modelID"] != pin {
		t.Fatal("missing in-flight checklist or reading", mid["state"], plan, usage)
	}
	second.resume()
	e, err := h.manager.Engine(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := e.Runs().Wait(ctx, rid); err != nil || done.State != "Succeeded" {
		t.Fatal(done.State, err)
	}
	var versions []int64
	var last app.ContextUsage
	var saved app.TodoPlan
	q := request{Op: "watch", WorkspaceID: id, SessionID: sid, RunID: rid, After: cursor}
	_, err = h.call(ctx, q, func(ev object) error {
		if ev["persistent"] == true {
			cursor++
			if ev["seq"] != cursor {
				t.Fatal("cursor gap", ev["seq"], cursor)
			}
		}
		switch ev["kind"] {
		case "context.usage":
			last = ev["data"].(app.ContextUsage)
			versions = append(versions, last.Version)
		case "todo.updated":
			if saved.Version != 0 || ev["taskID"] != mid["taskID"] {
				t.Fatal("duplicate or cross-task plan")
			}
			saved = ev["data"].(app.TodoPlan)
		}
		return nil
	})
	if err != nil || len(versions) != 3 || versions[0] != 2 || versions[1] != 3 || versions[2] != 4 || saved.Version != 1 || len(saved.Items) != 3 ||
		last.RequestID != usage["requestID"] || last.Source != app.ContextMeasured || last.UsedTokens != 22000 || last.Window != 128000 || last.Hard != 96000 {
		t.Fatal("remote watch replay", err, versions, saved.Version, last)
	}
	old := peers[id]
	p.ok(object{"op": "disconnect", "workspaceID": id})
	if _, err := old.admit(true); err == nil {
		t.Fatal("old transport admitted a write")
	}
	p.ok(object{"op": "reconnect", "workspaceID": id, "permission": "read", "decision": "confirm"})
	if status, _ := p.post(reviewGrant(id, fresh, pin)); status != 409 {
		t.Fatal("previous epoch grant replay", status)
	}
	send["key"] = "old-epoch"
	p.fail(send, 403, "授权当前模型目标")
	restored := p.ok(read)
	if restored["cursor"] != float64(cursor) || restored["todoPlan"].(object)["version"] != float64(1) ||
		restored["contextUsage"].(object)["usedTokens"] != float64(22000) || requests.Load() != 2 || old.starts.Load() != 0 {
		t.Fatal("reconnect rewrote the snapshot or dispatched work", restored["cursor"], cursor, requests.Load())
	}
	t.Logf("grant revisions=%v/%v/%v, model requests=2 TODO=1 items=3 usage=%v measured=22000/128000 cursor=%d", grant["grantRevision"], revoked["grantRevision"], fresh["grantRevision"], versions, cursor)
}

func TestSSHHTTPGrantAndPending(t *testing.T) {
	h, p, r := sshTestHost(t)
	ctx := t.Context()
	srv, seen := fakeProvider(t, "reply")
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[0].URL = srv.URL + "/v1" })
	id := p.ok(object{"op": "open", "host": "dev", "root": "/srv/probe", "permission": "write", "decision": "confirm"})["id"].(string)
	current := h.manager.Connection(id)
	create := object{"op": "create", "workspaceID": id}
	p.fail(create, 403, "授权当前模型目标")
	grant := func(ids ...string) {
		p.ok(reviewGrant(id, reviewAccess(p, id), ids...))
	}
	grant(h.models().selected)
	sid := p.ok(create)["id"].(string)
	e, err := h.manager.Engine(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	session, err := e.Sessions().Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if session.AccessMode != core.WorkspaceWrite {
		t.Fatal("write grant lost or escalated", session.AccessMode)
	}
	grant()
	p.fail(object{"op": "send", "workspaceID": id, "sessionID": sid, "text": "never send", "key": "revoked"}, 403, "授权当前模型目标")
	p.fail(object{"op": "compact", "workspaceID": id, "sessionID": sid, "key": "summary", "version": session.Version}, 403, "授权当前模型目标")
	now, err := e.Sessions().Get(ctx, sid)
	if err != nil || now.Version != session.Version || len(seen) != 0 {
		t.Fatal("revoked send changed session", err, now.Version, session.Version, len(seen))
	}
	p.ok(object{"op": "terminal", "workspaceID": id, "action": "start", "key": "start", "text": "sample"})
	(*r).lost = "job_input"
	input := object{"op": "terminal", "workspaceID": id, "action": "input", "jobID": "j1", "key": "input", "text": "hello"}
	p.fail(input, 409, "待核对")
	state := p.ok(object{"op": "bootstrap"})["workspaces"].([]any)[0].(object)
	if state["sshState"] != "pending" || state["unavailable"] != nil {
		t.Fatal(state)
	}
	p.fail(create, 409, "待核对")
	p.fail(input, 409, "待核对")
	if (*r).inputs != 1 {
		t.Fatal("input replayed")
	}
	p.ok(object{"op": "terminal", "workspaceID": id, "action": "output", "jobID": "j1"})
	p.ok(object{"op": "terminal", "workspaceID": id, "action": "stop", "jobID": "j1", "key": "stop"})
	if (*r).stops != 1 {
		t.Fatal("stop not delivered")
	}
	(*r).lost = ""
	if out := p.ok(object{"op": "sshReconcile", "workspaceID": id, "version": current.Epoch}); out["sshState"] != "ready" || (*r).inputs != 1 || len((*r).queries) != 1 {
		t.Fatal(out, (*r).queries)
	}
	if state := p.ok(object{"op": "disconnect", "workspaceID": id})["sshStop"]; state != "confirmed" {
		t.Fatal(state)
	}
	if _, ok := h.online.Load(id); ok {
		t.Fatal("stale engine")
	}
	state = p.ok(object{"op": "bootstrap"})["workspaces"].([]any)[0].(object)
	if state["sshState"] != "disconnected" || state["unavailable"] != true {
		t.Fatal(state)
	}
}

func TestSSHStopRequestDoesNotConfirmExit(t *testing.T) {
	h, p, r := sshTestHost(t)
	id := p.ok(object{"op": "open", "host": "dev", "root": "/srv/probe", "permission": "write", "decision": "confirm"})["id"].(string)
	(*r).exited = false
	p.ok(object{"op": "terminal", "workspaceID": id, "action": "start", "key": "start", "text": "sample"})
	p.ok(object{"op": "terminal", "workspaceID": id, "action": "stop", "jobID": "j1", "key": "stop"})
	state := p.ok(object{"op": "bootstrap"})["workspaces"].([]any)[0].(object)
	if state["sshState"] != "pending" || state["sshStop"] == "confirmed" || state["unavailable"] != nil {
		t.Error("stop without exit", state)
	}
	p.ok(object{"op": "terminal", "workspaceID": id, "action": "output", "jobID": "j1"})
	if stop := p.ok(object{"op": "disconnect", "workspaceID": id})["sshStop"]; stop != "unknown" || (*r).stops != 1 || (*r).waits == 0 {
		t.Fatal(stop, (*r).stops, (*r).waits)
	}
	if c := h.manager.Connection(id); c.State != "disconnected" || c.Stop != "unknown" {
		t.Fatal(c)
	}
}

func TestSSHBotDisclosureAndRevoke(t *testing.T) {
	h, p, _ := sshTestHost(t)
	ctx := t.Context()
	srv, seen := fakeProvider(t, "bot response")
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[0].URL = srv.URL + "/v1" })
	id := p.ok(object{"op": "open", "host": "dev", "root": "/srv/probe", "permission": "read", "decision": "confirm"})["id"].(string)
	pin := h.models().selected
	grant := func(ids ...string) {
		p.ok(reviewGrant(id, reviewAccess(p, id), ids...))
	}
	targets, err := h.targets(ctx)
	if err != nil || len(targets) != 1 {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(object{"Targets": []object{{"ID": id, "Name": "private-name", "ProjectID": "private-project"}}, "Tasks": []object{{"Number": 3, "WorkspaceID": id, "State": "Running"}}})
	b := &botChat{host: h}
	request := func() core.Request {
		return core.Request{Instructions: []prompt.Block{{ID: "global-bot", Content: "choose\nAuthorized catalog: " + string(raw)}}, Messages: []core.Message{{Role: "user", Text: "sample"}}}
	}
	req := request()
	_, _, err = b.botDestination(ctx, pin, &req)
	if err != nil || strings.Contains(req.Instructions[0].Content, id) || strings.Contains(req.Instructions[0].Content, "private-") {
		t.Fatal("unapproved catalog", err)
	}
	grant(pin)
	req = request()
	model, _, err := b.botDestination(ctx, pin, &req)
	if err != nil || !strings.Contains(req.Instructions[0].Content, "private-name") {
		t.Fatal("authorized target missing", err)
	}
	grant()
	if _, err = model.Generate(ctx, req); err == nil || len(seen) != 0 {
		t.Fatal("revoked catalog sent", err, len(seen))
	}
}

func TestSSHWithdrawWhileCatalogInUse(t *testing.T) {
	h, p, last := sshTestHost(t)
	ctx := t.Context()
	id := p.ok(object{"op": "open", "host": "dev", "root": "/srv/probe", "permission": "write", "decision": "confirm"})["id"].(string)
	before := *last
	pin := h.models().selected
	old, err := h.manager.Workspace(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	epoch := h.manager.Connection(id).Epoch
	grant := reviewGrant(id, reviewAccess(p, id), pin)
	p.ok(grant)
	if status, _ := p.post(object{"op": "open", "host": "another", "root": "/srv/probe", "permission": "write", "decision": "confirm"}); status != 409 {
		t.Fatal("second writer accepted", status)
	}
	if err = h.authorizeSSHRoute(old, epoch, pin); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 3 {
		wg.Go(func() {
			<-start
			for range 12 {
				_, _ = h.bootstrap(ctx)
				_, _ = h.targets(ctx)
				_, _ = h.call(ctx, request{Op: "sshAccess", WorkspaceID: id}, nil)
				_ = h.authorizeSSHRoute(old, epoch, pin)
			}
		})
	}
	close(start)
	close(before.done)
	if _, err = h.available(ctx, id); !errors.Is(err, core.ErrDenied) {
		t.Fatal("closed link still available", err)
	}
	p.ok(object{"op": "reconnect", "workspaceID": id, "permission": "read", "decision": "confirm"})
	if status, _ := p.post(grant); status != 409 {
		t.Fatal("stale epoch", status)
	}
	wg.Wait()
	if ctx.Err() != nil || h.sshWritable(id) || h.authorizeSSHRoute(old, epoch, pin) == nil {
		t.Fatal("old authorization survived", ctx.Err())
	}
	if _, ok := h.online.Load(id); !ok {
		t.Fatal("late notification cleared fresh engine")
	}
	p.ok(object{"op": "sshEnable", "decision": "disable"})
	if enabled, err := h.store().DesktopSSH(); enabled || err != nil {
		t.Fatal(enabled, err)
	}
}
func TestSSHOptionalTitleRouteIsIndependent(t *testing.T) {
	h, p, _ := sshTestHost(t)
	ctx := t.Context()
	srv, seen := fakeProvider(t, "main reply")
	savePolicy(t, h, func(d *settings.Document) {
		d.Catalog.Providers[0].URL = srv.URL + "/v1"
		d.Catalog.ToolModel = "audit"
	})
	id := p.ok(object{"op": "open", "host": "dev", "root": "/srv/probe", "permission": "read", "decision": "confirm"})["id"].(string)
	p.ok(reviewGrant(id, reviewAccess(p, id), h.models().selected))
	sid := p.ok(object{"op": "create", "workspaceID": id})["id"].(string)
	run := p.ok(object{"op": "send", "workspaceID": id, "sessionID": sid, "text": "sample", "key": "title"})["runID"].(string)
	e, err := h.manager.Engine(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.WatchRun(ctx, run, 0, func(ev app.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = h.manager.Disconnect(ctx, id); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 {
		t.Fatal("unexpected optional tool-model request", len(seen))
	}
}
