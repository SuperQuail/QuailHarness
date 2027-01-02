package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func replayState(t *testing.T, h *host, after int64) []object {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var rows []object
	_, err := h.call(ctx, request{Op: "watchState", After: after}, func(v object) error {
		rows = append(rows, v)
		if v["kind"] == "ready" || v["kind"] == "reset" {
			return io.EOF
		}
		return nil
	})
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	return rows
}

func TestWatchStateCommittedHandoff(t *testing.T) {
	h, c := probeHost(t, false)
	h.fallbackID, h.fallback = "fixture", core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "done"}, nil })
	start := int64(c.ok(object{"op": "bootstrap"})["revision"].(float64))
	w := c.ok(object{"op": "open", "root": t.TempDir(), "name": "private-workspace-name"})
	workspace := w["workspaceID"].(string)
	rows := replayState(t, h, start)
	if len(rows) != 2 || rows[0]["kind"] != "workspace.updated" || rows[0]["workspaceID"] != workspace || rows[1]["kind"] != "ready" || rows[1]["revision"] != rows[0]["revision"] {
		t.Fatal(rows)
	}
	if _, ok := h.online.Load(workspace); ok {
		t.Fatal("subscription activated an engine")
	}
	s := c.ok(object{"op": "create", "workspaceID": workspace, "title": "private-body"})
	c.fail(object{"op": "renameProject", "projectID": w["projectID"], "name": "private-error", "version": 99}, 409, "")
	rows = replayState(t, h, rows[0]["revision"].(int64))
	if len(rows) != 2 || rows[0]["kind"] != "session.created" || rows[0]["sessionID"] != s["id"] || rows[0]["workspaceID"] != workspace {
		t.Fatal(rows)
	}
	b, _ := json.Marshal(rows)
	if bytes.Contains(b, []byte("private")) || len(rows[0]) != 4 {
		t.Fatal("unexpected stream payload")
	}
	current := rows[1]["revision"].(int64)
	if got := replayState(t, h, current); len(got) != 1 || got[0]["kind"] != "ready" {
		t.Fatal(got)
	}
	if got := replayState(t, h, current+1); len(got) != 1 || got[0]["kind"] != "reset" || got[0]["revision"] != current {
		t.Fatal(got)
	}
	c.fail(object{"op": "watchState", "after": -1}, 400, "")
	c.fail(object{"op": "state"}, 400, "")
}

func TestWatchStateConcurrentReplayAndSlowReader(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := &host{life: ctx, boot: newHostStartup()}
	blocked, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- h.watchState(ctx, 0, func(v object) error {
			switch v["kind"] {
			case "ready":
				close(blocked)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			case "reset":
				if v["revision"] == int64(replayLimit+1) {
					return io.EOF
				}
			}
			return core.ErrConflict
		})
	}()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range replayLimit / 8 {
				h.publish(stateChange{kind: "run.changed", workspaceID: "w", sessionID: "s"})
			}
		})
	}
	wg.Wait()
	rows := replayState(t, h, 0)
	if len(rows) != replayLimit+1 || rows[replayLimit]["kind"] != "ready" {
		t.Fatal("wrong replay length", len(rows))
	}
	for i, v := range rows[:replayLimit] {
		if v["revision"] != int64(i+1) || v["kind"] != "run.changed" {
			t.Fatal(i, v)
		}
	}
	h.publish(stateChange{kind: "bot.changed"})
	close(release)
	if err := <-done; !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if rows := replayState(t, h, 0); len(rows) != 1 || rows[0]["kind"] != "reset" {
		t.Fatal(rows)
	}
	if rows := replayState(t, h, 1); len(rows) != replayLimit+1 || rows[0]["revision"] != int64(2) {
		t.Fatal("oldest replayable cursor lost")
	}
}

func TestWatchStateHTTPReconnectAndShutdown(t *testing.T) {
	life, stop := context.WithCancel(t.Context())
	h := &host{life: life, boot: newHostStartup()}
	ended := make(chan error, 3)
	p := &endpoint{token: "test", call: func(ctx context.Context, q request, emit func(object) error) (object, error) {
		v, err := h.call(ctx, q, emit)
		ended <- err
		return v, err
	}}
	server := httptest.NewUnstartedServer(p)
	p.host = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	defer stop()
	client := server.Client()
	client.Timeout = 12 * time.Second
	connect := func(after int64, auth bool) *http.Response {
		t.Helper()
		body, _ := json.Marshal(object{"op": "watchState", "after": after})
		r, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/api/workbench", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if auth {
			authorize(r, p.host, p.token)
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	denied := connect(0, false)
	denied.Body.Close()
	if denied.StatusCode != 403 {
		t.Fatal(denied.StatusCode)
	}
	read := func(d *json.Decoder, kind string, n int) {
		t.Helper()
		var v object
		if err := d.Decode(&v); err != nil || v["kind"] != kind || v["revision"] != float64(n) {
			t.Fatal(kind, n, v, err)
		}
	}
	wait := func() {
		t.Helper()
		select {
		case err := <-ended:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stream did not stop")
		}
	}
	first := connect(0, true)
	defer first.Body.Close()
	if first.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatal("not NDJSON")
	}
	d1 := json.NewDecoder(first.Body)
	read(d1, "ready", 0)
	h.publish(stateChange{kind: "settings.changed"})
	read(d1, "settings.changed", 1)
	first.Body.Close()
	wait()
	h.publish(stateChange{kind: "bot.changed"})
	second := connect(1, true)
	defer second.Body.Close()
	d2 := json.NewDecoder(second.Body)
	read(d2, "bot.changed", 2)
	read(d2, "ready", 2)
	third := connect(4, true)
	defer third.Body.Close()
	d3 := json.NewDecoder(third.Body)
	read(d3, "reset", 2)
	h.publish(stateChange{kind: "session.updated", workspaceID: "w", sessionID: "s"})
	read(d2, "session.updated", 3)
	read(d3, "session.updated", 3)
	stop()
	wait()
	wait()
}

func TestWatchStateRunCalibration(t *testing.T) {
	h, c := probeHost(t, false)
	h.boot = newHostStartup()
	h.boot.settings.finish(nil)
	h.boot.bot.finish(nil)
	h.fallbackID, h.fallback = "fixture", core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "done"}, nil })
	w := c.ok(object{"op": "open", "root": t.TempDir()})["workspaceID"].(string)
	sid := c.ok(object{"op": "create", "workspaceID": w, "title": "fixed"})["id"].(string)
	before := h.revision.Load()
	send := object{"op": "send", "workspaceID": w, "sessionID": sid, "key": "one", "text": "sensitive"}
	run := c.ok(send)["runID"].(string)
	e, _ := h.online.Load(w)
	if result, err := e.(*app.Engine).Runs().Wait(t.Context(), run); err != nil || result.State != "Succeeded" {
		t.Fatal(result.State, err)
	}
	if h.checkRuns(t.Context()) {
		t.Fatal("terminal target remained scheduled")
	}
	rows := replayState(t, h, before)
	if len(rows) != 3 || rows[0]["kind"] != "run.changed" || rows[1]["kind"] != "run.changed" || rows[1]["sessionID"] != sid {
		t.Fatal(rows)
	}
	after := h.revision.Load()
	if c.ok(send)["runID"] != run || after != h.revision.Load() {
		t.Fatal("replayed send caused another mutation")
	}
	h.botChanged("cold", sid)
	rows = replayState(t, h, after)
	if len(rows) != 3 || rows[0]["kind"] != "bot.changed" || rows[1]["kind"] != "session.updated" {
		t.Fatal(rows)
	}
	if _, ok := h.boot.runs.pending.Load(target{"cold", sid}); ok {
		t.Fatal("cold target scheduled")
	}
	life, cancel := context.WithCancel(t.Context())
	h.life = life
	h.trackRun(w, app.Run{SessionID: sid})
	done := make(chan struct{})
	go func() { h.monitorRuns(); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("monitor leaked")
	}
}
