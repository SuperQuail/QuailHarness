package workbench

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

func windowRequestID(i int) string { return fmt.Sprintf("12345678-abcd-4321-8765-%012d", i) }
func seedWindowRun(tx app.Transaction, id string, sid string, i int, state string, input core.Message) error {
	row := object{"ID": id, "SessionID": sid, "TaskID": "task-" + id, "State": state, "Cursor": 11, "Version": 5, "Started": time.Unix(int64(i+1), 0).UTC(), "ModelResponded": state == "Succeeded", "Input": input, "Key": "workbench/" + windowRequestID(i*3), "Result": object{"State": state, "RunID": id, "Reason": "model provider HTTP 429: private"}}
	row["Timeline"] = []object{{"Seq": 3, "Text": "repeat", "RequestKey": windowRequestID(i*3 + 1)}, {"Seq": 6, "Text": "repeat", "RequestKey": windowRequestID(i*3 + 2)}}
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return tx.Put("runs", id, b)
}
func TestMessagePageParityAndInvalidAnchors(t *testing.T) {
	ctx := t.Context()
	h, c := probeHost(t, false)
	h.fallback, h.fallbackID = offline{}, "host"
	w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir()})
	startupCheck(t, err)
	e, err := h.engine(ctx, w.ID)
	startupCheck(t, err)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
	startupCheck(t, err)
	st, err := app.OpenSQLite(ctx, filepath.Join(h.dataDir, "workspaces", w.ID, "engine"))
	startupCheck(t, err)
	defer st.(io.Closer).Close()
	states := []string{"Failed", "Succeeded", "Unknown", "Succeeded", "Failed"}
	startupCheck(t, st.Update(ctx, func(tx app.Transaction) error {
		var ms []core.Message
		for i, state := range states {
			id := fmt.Sprint("run", i)
			user := core.Message{ID: "user-" + id, RunID: id, Role: "user", Text: "repeat"}
			if state == "Succeeded" {
				user.Seq = int64(len(ms) + 1)
				ms = append(ms, user, core.Message{ID: "reply-" + id, RunID: id, Role: "assistant", Text: "answer", Seq: int64(len(ms) + 2)})
			}
			if err := seedWindowRun(tx, id, s.ID, i, state, user); err != nil {
				return err
			}
		}
		b, err := json.Marshal(ms)
		if err != nil {
			return err
		}
		return tx.Put("messages", s.ID, b)
	}))
	pageNo := 1
	read := func(t *testing.T, n int, before string) object {
		status, page := c.post(object{"op": "messages", "workspaceID": w.ID, "sessionID": s.ID, "before": before, "limit": n})
		if status != 200 {
			raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(before, "t1."))
			var cursor struct {
				S, N, R int
				L, F    bool
			}
			_ = json.Unmarshal(raw, &cursor)
			t.Fatalf("limit=%d page=%d beforeSeq=%d extra=%d revision=%d later=%v full=%v status=%d", n, pageNo, cursor.S, cursor.N, cursor.R, cursor.L, cursor.F, status)
		}
		return page
	}
	t.Run("uncommittedAnchor409", func(t *testing.T) {
		// There are only four committed messages. A fifth row must never be sought for a pending user.
		p := read(t, 1, "")
		before := p["previous"].(string)
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(before, "t1."))
		startupCheck(t, err)
		var edge object
		startupCheck(t, json.Unmarshal(raw, &edge))
		if edge["s"] != float64(4) || edge["n"] != float64(2) {
			t.Fatal("wrong committed anchor")
		}
		edge["s"] = 5
		edge["n"] = 1
		invalid, err := json.Marshal(edge)
		startupCheck(t, err)
		status, _ := c.post(object{"op": "messages", "workspaceID": w.ID, "sessionID": s.ID, "before": "t1." + base64.RawURLEncoding.EncodeToString(invalid), "limit": 1})
		if status != 409 {
			t.Fatalf("invalid fifth-row anchor got %d want 409", status)
		}
	})
	c.fail(object{"op": "messages", "workspaceID": w.ID, "sessionID": s.ID, "before": "expired", "limit": 100}, 409, "")
	c.fail(object{"op": "messages", "workspaceID": w.ID, "sessionID": s.ID, "limit": 201}, 400, "")
	all := read(t, 100, "")
	want := all["messages"].([]any)
	if len(want) != 19 || all["failureReason"] == nil || all["latest"] != true {
		t.Fatalf("full count=%d failure=%v latest=%v", len(want), all["failureReason"] != nil, all["latest"])
	}
	seen := map[any]bool{}
	ix := 0
	for i, state := range states {
		for a, seq := range []int{0, 3, 6} {
			v := want[ix].(object)
			ix++
			if v["text"] != "repeat" || v["runID"] != fmt.Sprint("run", i) || v["seq"] != float64(seq) || v["requestKey"] != windowRequestID(i*3+a) {
				t.Fatalf("line %d: seq=%v receiptMatch=%v", ix, v["seq"], v["requestKey"] == windowRequestID(i*3+a))
			}
		}
		if i != 0 {
			role := "failure"
			if state == "Succeeded" {
				role = "assistant"
			}
			if want[ix].(object)["role"] != role {
				t.Fatal("bad follow-up suppression", i)
			}
			ix++
		}
	}
	for _, raw := range want {
		id := raw.(object)["lineID"]
		if id == nil || id == "" || seen[id] {
			t.Fatal("line identity collision")
		}
		seen[id] = true
	}
	for _, n := range []int{1, 2, 3, 4, 7} {
		t.Run(fmt.Sprintf("limit%d", n), func(t *testing.T) {
			var got []any
			before := ""
			for page := 0; ; page++ {
				if page > 20 {
					t.Fatal("cursor loop")
				}
				pageNo = page + 1
				v := read(t, n, before)
				if v["latest"] != (page == 0) || page > 0 && (v["failureReason"] != nil || v["approvalID"] != nil || v["runID"] != "" || v["session"].(object)["verified"] != false) {
					t.Fatal("stale ownership", page)
				}
				got = append(v["messages"].([]any), got...)
				before, _ = v["previous"].(string)
				if before == "" {
					break
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("page size %d: got %d want %d", n, len(got), len(want))
			}
		})
	}
}

func TestWatchStateHTTPReplayBoundaries(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	h, client := probeHost(t, false)
	if code, _ := client.post(object{"op": "state"}); code == 200 {
		t.Fatal("state fallback")
	}
	client.fail(object{"op": "watchState", "after": -1}, 400, "")
	srv := httptest.NewUnstartedServer(client.p)
	client.p.host = srv.Listener.Addr().String()
	srv.Start()
	defer srv.Close()
	defer cancel()
	pub := func() { h.publish(stateChange{kind: "session.updated", workspaceID: "w", sessionID: "s"}) }
	for range 257 {
		pub()
	}
	open := func(after int) (func(string, int), func()) {
		ctx, stop := context.WithCancel(ctx)
		raw, _ := json.Marshal(object{"op": "watchState", "after": after})
		req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+"/api/workbench", bytes.NewReader(raw))
		startupCheck(t, err)
		authorize(req, client.p.host, client.p.token)
		res, err := srv.Client().Do(req)
		startupCheck(t, err)
		if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), "ndjson") {
			t.Fatal("bad stream", res.StatusCode)
		}
		d := json.NewDecoder(res.Body)
		return func(kind string, rev int) {
			var v object
			startupCheck(t, d.Decode(&v))
			if v["kind"] != kind || v["revision"] != float64(rev) {
				t.Fatal("wrong event", v["kind"], v["revision"], kind, rev)
			}
		}, func() { stop(); res.Body.Close() }
	}
	recv, close1 := open(1)
	for i := 2; i <= 257; i++ {
		recv("session.updated", i)
	}
	recv("ready", 257)
	pub()
	recv("session.updated", 258)
	close1()
	pub()
	pub()
	recv, close2 := open(258)
	recv("session.updated", 259)
	recv("session.updated", 260)
	recv("ready", 260)
	close2()
	for _, after := range []int{0, 9999} {
		start := int(h.revision.Load())
		recv, close3 := open(after)
		recv("reset", start)
		pub()
		recv("session.updated", start+1)
		close3()
	}
	ch := make(chan object, 4)
	done := make(chan error, 1)
	block := make(chan struct{})
	ctx2, end := context.WithCancel(ctx)
	defer end()
	go func() {
		done <- h.watchState(ctx2, h.revision.Load(), func(v object) error {
			ch <- v
			if v["kind"] == "ready" {
				select {
				case <-block:
				case <-ctx2.Done():
				}
			}
			return nil
		})
	}()
	expect := func(kind string) {
		select {
		case v := <-ch:
			if v["kind"] != kind || v["revision"] != h.revision.Load() {
				t.Fatal("overflow", v["kind"])
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	expect("ready")
	for range 257 {
		pub()
	}
	close(block)
	expect("reset")
	pub()
	expect("session.updated")
	end()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("subscriber leaked")
	}
}
