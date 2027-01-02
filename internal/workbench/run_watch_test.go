package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestRunWatchContextUsageFromDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	h, c := probeHost(t, false)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	h.fallbackID, h.fallback = "offline", core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		calls.Add(1)
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		}
		input, cached, write := int64(14000), int64(6000), int64(2000)
		return core.Reply{Text: "answer", Usage: core.Usage{InputTokens: &input, CacheReadTokens: &cached, CacheWriteTokens: &write}}, nil
	})
	wid := c.ok(object{"op": "open", "root": t.TempDir()})["workspaceID"].(string)
	e, err := h.engine(ctx, wid)
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: wid})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Send(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	read := object{"op": "messages", "workspaceID": wid, "sessionID": s.ID}
	head := c.ok(read)
	before, _ := head["contextUsage"].(object)
	if head["state"] != "Running" || before["source"] != "estimate" || before["version"] != float64(1) || before["requestID"] == "" {
		t.Fatal("missing in-flight estimate", before)
	}
	close(release)
	if res, err := e.Runs().Wait(ctx, r.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res.State, err)
	}
	final := c.ok(read)
	after, _ := final["contextUsage"].(object)
	if after["requestID"] != before["requestID"] || after["turnID"] != before["turnID"] || after["source"] != "measured" ||
		after["usedTokens"] != float64(22000) || after["version"] != float64(2) || final["session"].(object)["tokens"] != float64(22000) {
		t.Fatal("snapshot did not contain normalized input", after)
	}
	var readings int
	err = h.watchRun(ctx, e, request{WorkspaceID: wid, SessionID: s.ID, RunID: r.ID, After: int64(head["cursor"].(float64))}, func(ev object) error {
		if ev["kind"] == "context.usage" {
			readings++
			data, _ := json.Marshal(ev["data"])
			var payload object
			if json.Unmarshal(data, &payload) != nil || !reflect.DeepEqual(payload, after) || ev["taskID"] != r.TaskID {
				t.Fatal("watch and messages differ", payload, after)
			}
		}
		return nil
	})
	if err != nil || readings != 1 || calls.Load() != 1 {
		t.Fatal("receipt replay or extra dispatch", readings, calls.Load(), err)
	}
}

func TestRunWatchBindingAndHead(t *testing.T) {
	h, c := probeHost(t, false)
	h.fallbackID, h.fallback = "offline", core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: "answer", ReasoningSummary: "public"}, nil
	})
	ctx := t.Context()
	wid := c.ok(object{"op": "open", "root": t.TempDir()})["workspaceID"].(string)
	e, err := h.engine(ctx, wid)
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: wid})
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.Chat(ctx, "input")
	if err != nil || result.State != "Succeeded" {
		t.Fatal(result.State, err)
	}
	r, err := e.Runs().Status(ctx, result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	q := object{"op": "watch", "workspaceID": wid, "sessionID": s.ID, "runID": r.ID, "after": 0}
	for _, key := range []string{"workspaceID", "sessionID", "runID", "after"} {
		t.Run("missing_"+key, func(t *testing.T) {
			bad := maps.Clone(q)
			delete(bad, key)
			if code, _ := c.post(bad); code != 400 {
				t.Fatalf("missing %s accepted, status %d", key, code)
			}
		})
	}
	for _, cursor := range []any{nil, "0", 0.5, -1, r.Cursor + 1} {
		bad := maps.Clone(q)
		bad["after"] = cursor
		want := 400
		switch cursor.(type) {
		case int, int64:
			want = 409
		}
		if code, _ := c.post(bad); code != want {
			t.Errorf("after=%v status=%d want=%d", cursor, code, want)
		}
	}
	bad := maps.Clone(q)
	bad["sessionID"] = "other"
	c.fail(bad, 403, "")
	bad = maps.Clone(q)
	bad["taskID"] = r.TaskID
	c.fail(bad, 400, "")
	bad["op"] = "watchAgent"
	c.fail(bad, 403, "") // The run root is never an authorized child.
	delete(bad, "after")
	c.fail(bad, 400, "")
	bad["after"] = nil
	c.fail(bad, 400, "")
	bad["after"] = 0
	delete(bad, "taskID")
	c.fail(bad, 400, "")
	q["after"] = r.Cursor
	c.ok(q)
	read := object{"op": "messages", "workspaceID": wid, "sessionID": s.ID, "limit": 1}
	view := c.ok(read)
	if view["taskID"] != r.TaskID || view["runID"] != r.ID || view["cursor"] != float64(r.Cursor) || view["version"] != float64(r.Version) {
		t.Errorf("latest page lost root binding: %v", view)
	}
	read["before"] = view["previous"]
	older := c.ok(read)
	for _, field := range []string{"contextUsage", "todoPlan", "taskID", "version", "cursor"} {
		if _, present := view[field]; !present {
			t.Errorf("latest missing %s", field)
		}
		if _, present := older[field]; present {
			t.Errorf("older page exposed %s", field)
		}
	}
}

// Insert synthetic producer transactions into an isolated Store. No runtime
// hook, tool registration or provider is needed to exercise the HTTP boundary.
func putWatchBatch(t *testing.T, st app.Store, r app.Run, events ...app.Event) app.Run {
	t.Helper()
	err := st.Update(t.Context(), func(tx app.Transaction) error {
		b, err := tx.Get("runs", r.ID)
		if err != nil {
			return err
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(b, &row); err != nil {
			return err
		}
		for _, ev := range events {
			r.Cursor++
			ev.RunID, ev.Seq, ev.Persistent, ev.Version = r.ID, r.Cursor, true, r.Version
			if ev.TaskID == "" {
				ev.TaskID = r.TaskID
			}
			if bucket := map[string]string{"context.usage": "context_usage", "todo.updated": "todo_plans"}[ev.Kind]; bucket != "" {
				data, err := json.Marshal(object{"RunID": r.ID, "TaskID": ev.TaskID, "Value": ev.Data})
				if err != nil {
					return err
				}
				if err := tx.Put(bucket, ev.TaskID, data); err != nil {
					return err
				}
			}
			b, err = json.Marshal(ev)
			if err != nil {
				return err
			}
			if err := tx.Put("events:"+r.ID, fmt.Sprintf("%020d", ev.Seq), b); err != nil {
				return err
			}
		}
		row["Cursor"], _ = json.Marshal(r.Cursor)
		row["State"], _ = json.Marshal(r.State)
		row["ApprovalID"], _ = json.Marshal(r.ApprovalID)
		b, err = json.Marshal(row)
		if err != nil {
			return err
		}
		return tx.Put("runs", r.ID, b)
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRunWatchReplayProjectionAndCalibration(t *testing.T) {
	ctx := t.Context()
	st := app.NewMemoryStore()
	var modelCalls atomic.Int32
	e, err := app.Open(ctx, app.Config{Store: st, Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		modelCalls.Add(1)
		return core.Reply{Text: "done"}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Chat(ctx, "ask")
	if err != nil || res.State != "Succeeded" {
		t.Fatal(res.State, err)
	}
	r, err := e.Runs().Status(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	h := &host{boot: newHostStartup(), life: ctx}
	h.boot.settings.finish(nil)
	h.boot.bot.finish(nil)
	h.online.Store("w", e)
	r.State = "Running"
	h.trackRun("w", r)
	base, calls := r.Cursor, modelCalls.Load()
	usage := app.Event{Kind: "context.usage", TurnID: "t", Data: json.RawMessage(`{"version":2,"requestID":"req","turnID":"t","modelID":"m","usedTokens":22000,"window":128000,"reserve":512,"soft":100000,"hard":127488,"source":"measured","compacting":false,"hidden":"private"}`)}
	plan := app.Event{Kind: "todo.updated", Data: json.RawMessage(`{"version":3,"items":[{"id":"a","text":"check","status":"completed","hidden":"private"}],"hidden":"private"}`)}
	child := usage
	child.TaskID = "child"
	r = putWatchBatch(t, st, r, usage, child, plan)
	if !h.checkRuns(ctx) || h.revision.Load() != 0 {
		t.Errorf("only usage and TODO must not invalidate global state, revision=%d", h.revision.Load())
	}
	ops := map[string]int{}
	p := &endpoint{host: "127.0.0.1:4199", token: "fixture", call: func(ctx context.Context, q request, emit func(object) error) (object, error) {
		ops[q.Op]++
		ctx = context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{"w": e})
		return h.call(ctx, q, emit)
	}}
	read := func(after, stop int64) []object {
		t.Helper()
		body, _ := json.Marshal(object{"op": "watch", "workspaceID": "w", "sessionID": s.ID, "runID": r.ID, "after": after})
		requestCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		req := httptest.NewRequestWithContext(requestCtx, "POST", "/api/workbench", bytes.NewReader(body))
		authorize(req, p.host, p.token)
		w := &watchRecorder{ResponseRecorder: httptest.NewRecorder(), left: stop, cancel: cancel}
		p.ServeHTTP(w, req)
		if w.Code != 200 || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("unsafe or rejected watch: %d %s", w.Code, w.Body.String())
		}
		d := json.NewDecoder(w.Body)
		var events []object
		for d.More() {
			var ev object
			if err := d.Decode(&ev); err != nil {
				t.Fatal(err)
			}
			after++
			if len(ev) != 8 || ev["persistent"] != true || ev["seq"] != float64(after) || ev["runID"] != r.ID || ev["taskID"] == "" || ev["version"] == nil {
				t.Fatalf("invalid event envelope %v", ev)
			}
			events = append(events, ev)
		}
		return events
	}
	full := read(base, 3)
	first, rest := read(base, 1), read(base+1, 2)
	if len(full) != 3 || !reflect.DeepEqual(full, append(first, rest...)) || !reflect.DeepEqual(rest, read(base+1, 2)) {
		t.Fatal("disconnect or duplicate replay changed stream", full, first, rest)
	}
	if full[0]["data"].(object)["usedTokens"] != float64(22000) || full[0]["data"].(object)["version"] != float64(2) ||
		full[1]["taskID"] != "child" || full[1]["data"] != nil || full[2]["data"].(object)["version"] != float64(3) {
		t.Fatal("wrong task projection", full)
	}
	if !reflect.DeepEqual(ops, map[string]int{"watch": 4}) || h.revision.Load() != 0 || modelCalls.Load() != calls {
		t.Fatalf("unexpected side effects: ops=%v revision=%d model delta=%d", ops, h.revision.Load(), modelCalls.Load()-calls)
	}
	t.Logf("four watch subscriptions: messages=%d bootstrap=%d inspect=%d model=%d state notifications=%d", ops["messages"], ops["bootstrap"], ops["inspect"], modelCalls.Load()-calls, h.revision.Load())
	r = putWatchBatch(t, st, r, app.Event{Kind: "run.append", Data: json.RawMessage(`{"text":"private"}`)}, plan)
	if !h.checkRuns(ctx) || h.revision.Load() != 1 {
		t.Fatal("mixed batch lost body change")
	}
	r.ApprovalID = "approval"
	r = putWatchBatch(t, st, r, usage)
	if !h.checkRuns(ctx) || h.revision.Load() != 2 {
		t.Fatal("approval change lost")
	}
	r.State, r.ApprovalID = "Succeeded", ""
	r = putWatchBatch(t, st, r, app.Event{Kind: "run.finished"})
	if h.checkRuns(ctx) || h.revision.Load() != 3 {
		t.Fatal("terminal change lost")
	}
	if rows := read(base+3, 0); len(rows) != 4 || rows[0]["data"] != nil || rows[3]["kind"] != "run.finished" {
		t.Fatal("unsafe append or lost terminal", rows)
	}
	if _, err := h.call(context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{"other": e}), request{Op: "watch", WorkspaceID: "other", SessionID: s.ID, RunID: r.ID}, func(object) error { return errors.New("event escaped") }); !errors.Is(err, core.ErrDenied) {
		t.Fatal("cross-workspace watch", err)
	}
}

func TestRunWatchChildDetail(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	st := app.NewMemoryStore()
	started := make(chan struct{}, 2)
	e, err := app.Open(ctx, app.Config{Store: st, Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport), Model: core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		started <- struct{}{}
		<-ctx.Done()
		return core.Reply{}, ctx.Err()
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Send(ctx, "parent")
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Agents().Spawn(ctx, r.TaskID, app.SpawnOptions{Task: "check", Isolation: "read_only"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	r, err = e.Runs().Status(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	usage := func(task string, tokens int) app.Event {
		b, _ := json.Marshal(app.ContextUsage{Version: 2, RequestID: task, TurnID: task, ModelID: "host", UsedTokens: tokens, Window: 128000, Source: app.ContextMeasured})
		return app.Event{Kind: "context.usage", TaskID: task, TurnID: task, Data: b}
	}
	base := r.Cursor
	r = putWatchBatch(t, st, r, usage(r.TaskID, 22000), usage(child.TaskID, 8000),
		app.Event{Kind: "model.reasoning", TaskID: child.TaskID, Data: json.RawMessage(`{"text":"never send"}`)},
		app.Event{Kind: "todo.updated", TaskID: r.TaskID, Data: json.RawMessage(`{"version":4,"items":[{"id":"check","text":"复核","status":"pending"}]}`)})
	ctx = context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{"w": e})
	h := &host{}
	q := request{Op: "messages", WorkspaceID: "w", SessionID: s.ID, RunID: r.ID}
	v, err := h.call(ctx, q, nil)
	if err != nil || v["taskID"] != r.TaskID || v["cursor"] != r.Cursor || v["contextUsage"].(*app.ContextUsage).UsedTokens != 22000 || v["todoPlan"].(*app.TodoPlan).Version != 4 {
		t.Fatal("wrong head snapshot", v, err)
	}
	q.Op, q.After = "watch", base
	n := 0
	stop := errors.New("done")
	_, err = h.call(ctx, q, func(ev object) error {
		n++
		if ev["seq"] != base+int64(n) || ev["version"] != r.Version || ev["taskID"] == child.TaskID && ev["data"] != nil {
			t.Fatal("child content escaped or sequence lost", ev)
		}
		if n == 4 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	q.Op, q.TaskID = "agentDetail", child.TaskID
	v, err = h.call(ctx, q, nil)
	got, _ := v["contextUsage"].(*app.ContextUsage)
	if err != nil || got == nil || got.UsedTokens != 8000 || v["goal"] != "check" || v["todoPlan"] != nil {
		t.Fatal("authorized child detail did not isolate usage", v, err)
	}
	q.TaskID = r.TaskID
	if v, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) || v != nil {
		t.Fatal("root accepted as child", v, err)
	}
}

func TestRunWatchWithholdsControlsWithoutSnapshot(t *testing.T) {
	ctx := t.Context()
	st := app.NewMemoryStore()
	e, err := app.Open(ctx, app.Config{Store: st, Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: "verified answer"}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if done, err := s.Chat(ctx, "request"); err != nil || done.State != "Succeeded" {
		t.Fatal(done.State, err)
	}
	snap, err := s.RunSnapshot(ctx)
	if err != nil || snap.TaskID == "" {
		t.Fatal("missing initial run", err)
	}
	ctx = context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{"w": e})
	h := &host{}
	q := request{Op: "messages", WorkspaceID: "w", SessionID: s.ID}
	if head, err := h.call(ctx, q, nil); err != nil || head["runID"] != snap.ID || head["taskID"] != snap.TaskID {
		t.Fatal("missing verified head", err)
	}
	assertReadOnly := func() {
		t.Helper()
		page, err := h.call(ctx, q, nil)
		if err != nil || page["historyOnly"] != true || page["loadFailed"] == true || page["runID"] != "" || page["session"].(object)["historyOnly"] != true {
			t.Fatal("unverified snapshot exposed controls or hid the transcript", err)
		}
		if lines := page["messages"].([]object); len(lines) != 2 || lines[1]["text"] != "verified answer" {
			t.Fatal("lost verified body")
		}
		for _, field := range []string{"taskID", "version", "cursor", "contextUsage", "todoPlan", "approvalID"} {
			if _, present := page[field]; present {
				t.Fatalf("exposed %s without a verified snapshot", field)
			}
		}
	}
	if err := st.Update(ctx, func(tx app.Transaction) error {
		data, err := json.Marshal(object{"RunID": "other", "TaskID": snap.TaskID, "Value": app.ContextUsage{Version: 1}})
		if err != nil {
			return err
		}
		return tx.Put("context_usage", snap.TaskID, data)
	}); err != nil {
		t.Fatal(err)
	}
	assertReadOnly()
	// Restore the component, then damage only the header. Even a client
	// holding the previous run ID and version must not regain controls.
	if err := st.Update(ctx, func(tx app.Transaction) error {
		if err := tx.Delete("context_usage", snap.TaskID); err != nil {
			return err
		}
		data, err := tx.Get("runs", snap.ID)
		if err != nil {
			return err
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		row["Cursor"] = json.RawMessage(`"unfamiliar shape"`)
		data, err = json.Marshal(row)
		if err != nil {
			return err
		}
		return tx.Put("runs", snap.ID, data)
	}); err != nil {
		t.Fatal(err)
	}
	assertReadOnly()
	q.RunID = snap.ID
	for _, op := range []string{"watch", "runControl"} {
		q.Op = op
		if op == "runControl" {
			q.Action, q.Key, q.Version = "cancel", "corrupt-header", snap.Version
		}
		result, err := h.call(ctx, q, func(object) error { t.Fatal("event escaped"); return nil })
		if err == nil || result != nil || h.revision.Load() != 0 {
			t.Fatalf("%s accepted an unreadable run", op)
		}
	}
}

type watchRecorder struct {
	*httptest.ResponseRecorder
	left   int64
	cancel context.CancelFunc
}

func (w *watchRecorder) Flush() {
	w.ResponseRecorder.Flush()
	w.left--
	if w.left == 0 {
		w.cancel()
	}
}
