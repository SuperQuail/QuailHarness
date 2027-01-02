package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func todoTools() toolset.Set { return toolset.Only("todo_list", "todo_write") }

func todoCall(name, args string) core.ToolCall {
	def, _ := BuiltinTool(name)
	return core.ToolCall{Tool: def.Ref, Args: json.RawMessage(args)}
}

const todoFirst = `{"expected_version":0,"items":[{"id":"a","text":"核实输入","status":"in_progress"},{"id":"b","text":"检查输出","status":"pending"}]}`

func TestTodoArgumentRules(t *testing.T) {
	write, ok := BuiltinTool("todo_write")
	list, listed := BuiltinTool("todo_list")
	if !ok || !listed {
		t.Fatal("App is missing todo_write or todo_list")
	}
	for _, d := range []core.ToolDef{write, list} {
		name := d.Ref.Name
		if _, exists := core.BuiltinTool(name); exists || !DefaultTool(name) || WriteTool(name) || effectful(core.ToolCall{Tool: d.Ref}) || d.Ref.Version != "s"+digest(d.Schema)[:24] {
			t.Fatalf("incorrect catalog or effect classification for %s", name)
		}
		t.Log(name, d.Ref.Version)
	}
	if ValidateToolArgs(list, raw(fields{})) != nil || ValidateToolArgs(list, raw(fields{"task_id": "x"})) == nil {
		t.Fatal("list must resolve its own task")
	}
	var restored core.ToolDef
	if err := json.Unmarshal(raw(write), &restored); err != nil {
		t.Fatal(err)
	}
	items := make([]TodoItem, 65)
	for i := range items {
		items[i] = TodoItem{ID: fmt.Sprintf("step-%d", i), Text: strings.Repeat("测", 512), Status: TodoPending}
	}
	items[0].ID = strings.Repeat("a", 64)
	for _, good := range []string{todoFirst, `{"expected_version":0,"items":[]}`, string(raw(fields{"expected_version": 5, "items": items[:64]}))} {
		if err := ValidateToolArgs(restored, json.RawMessage(good)); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{
		`{}`, `{"items":[]}`, `{"expected_version":0}`, `{"expected_version":0,"items":null}`,
		`{"expected_version":0,"run_id":"other","items":[]}`, `{"expected_version":0,"items":[],"items":[]}`,
		`{"expected_version":1.5,"items":[]}`, `{"expected_version":-1,"items":[]}`,
		strings.Replace(todoFirst, `"a"`, `"b"`, 1), strings.Replace(todoFirst, `"a"`, `" "`, 1),
		strings.Replace(todoFirst, `"a"`, `"../other"`, 1), strings.Replace(todoFirst, `"a"`, `"`+strings.Repeat("a", 65)+`"`, 1),
		strings.Replace(todoFirst, "核实输入", "   ", 1), strings.Replace(todoFirst, "核实输入", `line\u0000`, 1),
		strings.Replace(todoFirst, "核实输入", strings.Repeat("测", 513), 1), strings.Replace(todoFirst, "pending", "done", 1),
		strings.Replace(todoFirst, `"text"`, `"taskID":"other","text"`, 1), string(raw(fields{"expected_version": 1, "items": items})),
	} {
		if ValidateToolArgs(restored, json.RawMessage(bad)) == nil {
			t.Errorf("accepted invalid plan %.90s", bad)
		}
	}
}

func TestTodoAccessAndReplay(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Mode: core.ReadOnly, Model: core.ModelFunc(calls.generate), Toolset: todoTools().With(toolset.Delegation, toolset.Discovery), MaxChildren: 1, MaxParallel: 1})
	s := mustCreate(t, e, SessionConfig{Scope: "work"})
	r, err := s.Send(ctx, "plan")
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, false)
	call := todoCall("todo_write", todoFirst)
	one, err := e.Tools().Call(ctx, r.TaskID, call, Key("original"))
	if err != nil || one.State != "Succeeded" {
		t.Fatal(one, err)
	}
	if got, err := e.Tools().Call(ctx, r.TaskID, call, Key("original")); err != nil || !reflect.DeepEqual(got, one) {
		t.Fatal("retry produced a new receipt", got, err)
	}
	other := todoCall("todo_write", `{"expected_version":1,"items":[]}`)
	if _, err := e.Tools().Call(ctx, r.TaskID, other, Key("original")); !errors.Is(err, core.ErrConflict) {
		t.Fatal("accepted changed payload for a used key", err)
	}
	if stale, err := e.Tools().Call(ctx, r.TaskID, call, Key("stale")); err != nil || stale.State != "Failed" || stale.Failure == nil || stale.Failure.Code != "conflict" || !strings.Contains(string(stale.Data), `"version":1`) {
		t.Fatal("missing current version", stale, string(stale.Data), err)
	}
	if got, err := e.Tools().Call(ctx, r.TaskID, other, Key("clear")); err != nil || got.State != "Succeeded" || !strings.Contains(string(got.Data), `"items":[]`) {
		t.Fatal("unable to clear plan", got, err)
	}
	if got, err := e.Tools().Call(ctx, r.TaskID, call, Key("original")); err != nil || !reflect.DeepEqual(got, one) {
		t.Fatal("late replay lost original receipt", got, err)
	}
	if plan, err := s.RunSnapshot(ctx); err != nil || plan.TodoPlan == nil || plan.TodoPlan.Version != 2 || len(plan.TodoPlan.Items) != 0 {
		t.Fatal("late replay replaced plan", plan, err)
	}
	child, err := e.Agents().Spawn(ctx, r.TaskID, SpawnOptions{Task: "read", Isolation: "read_only"})
	if err != nil {
		t.Fatal(err)
	}
	childRequest := calls.next(t, ctx, true).req
	assertTodoDenied(t, ctx, e, child.TaskID, childRequest)
	// A handler running as the child cannot borrow the known parent task ID.
	childCtx := context.WithValue(ctx, childIdentity{}, child.ID)
	assertTodoDenied(t, childCtx, e, r.TaskID, childRequest)
	if _, err := e.Tools().Call(childCtx, r.TaskID, call, Key("original")); !errors.Is(err, core.ErrDenied) {
		t.Fatal("child replayed its parent's receipt", err)
	}
	if _, err := e.Tools().Result(childCtx, one.CallID); !errors.Is(err, core.ErrDenied) {
		t.Fatal("child read its parent's receipt", err)
	}
	bot, err := e.StartBotSession(ctx, botDispatch("dispatch", "read", core.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	assertTodoDenied(t, ctx, e, bot.TaskID, calls.next(t, ctx, false).req)
	for _, c := range []SessionConfig{{}, {Scope: "work", MainToolset: toolset.None()}, {Scope: "work", Temporary: true}} {
		other, err := mustCreate(t, e, c).Send(ctx, "check")
		if err != nil {
			t.Fatal(err)
		}
		assertTodoDenied(t, ctx, e, other.TaskID, calls.next(t, ctx, false).req)
	}
	plain := mustOpen(t, Config{Model: noToolCatalogModel{core.ModelFunc(calls.generate)}, Toolset: todoTools().With(toolset.Discovery)})
	plainRun, err := mustCreate(t, plain, SessionConfig{Scope: "work"}).Send(ctx, "plain")
	if err != nil {
		t.Fatal(err)
	}
	assertTodoDenied(t, ctx, plain, plainRun.TaskID, calls.next(t, ctx, false).req)
}

func assertTodoDenied(t *testing.T, ctx context.Context, e *Engine, taskID string, req core.Request) {
	t.Helper()
	if strings.Contains(string(raw(req.Tools)), "todo_") || strings.Contains(string(raw(req.Instructions)), "todo_") {
		t.Fatal("unexpected TODO tool or prompt")
	}
	if defs, err := e.Tools().Search(ctx, taskID, "todo_"); err != nil || len(defs) > 0 {
		t.Fatal("restricted tools discoverable", defs, err)
	}
	for _, c := range []core.ToolCall{todoCall("todo_list", `{}`), todoCall("todo_write", todoFirst)} {
		if _, err := e.Tools().Load(ctx, taskID, c.Tool); !errors.Is(err, core.ErrDenied) {
			t.Fatal("restricted tool loaded", err)
		}
		if d, err := e.Policy().Check(ctx, taskID, c); err != nil || d.Verdict != "deny" {
			t.Fatal("restricted tool authorized", d, err)
		}
		if v, err := e.Tools().Call(ctx, taskID, c); !errors.Is(err, core.ErrDenied) && (err != nil || v.State != "Denied") {
			t.Fatal("restricted tool executed", v, err)
		}
	}
}

func TestTodoAndContextUsage(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	model := dispatchBudgetModel{window: 128000, output: 32000, costTestModel: costTestModel{ModelFunc: calls.generate}}
	cfg := Config{Model: model, Mode: core.ReadOnly, Toolset: todoTools(), DataDir: t.TempDir(), Root: t.TempDir()}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "work"})
	r, err := s.Send(ctx, "check the plan")
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, false)
	initial := liveReading(t, ctx, s, r)
	first.answer <- core.Reply{Usage: costUsage(15000, 2, 0), Calls: []core.ProposedCall{callForTest("write", "todo_write", todoFirst)}}
	second := calls.next(t, ctx, false)
	pending := liveReading(t, ctx, s, r)
	before, err := s.RunSnapshot(ctx)
	if err != nil || before.TodoPlan == nil || before.TodoPlan.Version != 1 || len(before.TodoPlan.Items) != 2 ||
		pending.Version != 3 || pending.Source != ContextCalibrated || pending.TurnID == initial.TurnID {
		t.Fatal("tool and subsequent dispatch", before, pending, err)
	}
	clear := todoCall("todo_write", `{"expected_version":1,"items":[]}`)
	result, err := e.Tools().Call(ctx, r.TaskID, clear, Key("clear"))
	if err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	after, err := s.RunSnapshot(ctx)
	if err != nil || after.Cursor != before.Cursor+1 || after.Version != before.Version || after.TodoPlan == nil ||
		after.TodoPlan.Version != 2 || len(after.TodoPlan.Items) != 0 || liveReading(t, ctx, s, r) != pending {
		t.Fatal("checklist changed the active request", after, err)
	}
	second.answer <- core.Reply{Text: "done", Usage: costUsage(22000, 2, 0)}
	if done, err := e.Runs().Wait(ctx, r.ID); err != nil || done.State != "Succeeded" {
		t.Fatal(done, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.DisplayTimelinePage(ctx, "", 1)
	last := liveReading(t, ctx, s, r)
	if err != nil || page.Snapshot == nil || page.Snapshot.TodoPlan == nil || page.Snapshot.TodoPlan.Version != 2 ||
		len(page.Snapshot.TodoPlan.Items) != 0 || page.Snapshot.ContextUsage == nil || *page.Snapshot.ContextUsage != last ||
		last.Version != 4 || last.RequestID != pending.RequestID || last.Source != ContextMeasured || last.UsedTokens != 22000 {
		t.Fatal("restart lost independent versions", page.Snapshot, last, err)
	}
	t.Logf("reopened plan=%d items=0 usage=%d measured=%d window=%d", page.Snapshot.TodoPlan.Version, last.Version, last.UsedTokens, last.Window)
}

func TestTodoModelLifecycle(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Root: t.TempDir(), Model: core.ModelFunc(calls.generate), Mode: core.ReadOnly, Toolset: todoTools(), MaxParallel: 1}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "work"})
	r, err := s.Send(ctx, "核对输入和输出")
	if err != nil {
		t.Fatal(err)
	}
	turn := calls.next(t, ctx, false)
	for _, name := range todoTools().Names() {
		if !slices.ContainsFunc(turn.req.Tools, func(d core.ToolDef) bool { return d.Ref.Name == name }) || !strings.Contains(string(raw(turn.req.Instructions)), name) {
			t.Fatalf("model missing %s or its instructions", name)
		}
	}
	steps := []struct {
		id, name, args string
		version        int64
		want           []TodoItem
	}{
		{"empty", "todo_list", `{}`, 0, []TodoItem{}},
		{"create", "todo_write", todoFirst, 1, []TodoItem{{"a", "核实输入", TodoInProgress}, {"b", "检查输出", TodoPending}}},
		{"edit", "todo_write", `{"expected_version":1,"items":[{"id":"b","text":"核对实际输出","status":"in_progress"},{"id":"a","text":"核实输入","status":"completed"}]}`, 2, []TodoItem{{"b", "核对实际输出", TodoInProgress}, {"a", "核实输入", TodoCompleted}}},
		{"stale", "todo_write", todoFirst, 2, nil},
		{"read", "todo_list", `{}`, 2, []TodoItem{{"b", "核对实际输出", TodoInProgress}, {"a", "核实输入", TodoCompleted}}},
		{"done", "todo_write", `{"expected_version":2,"items":[{"id":"b","text":"核对实际输出","status":"completed"},{"id":"a","text":"核实输入","status":"completed"}]}`, 3, []TodoItem{{"b", "核对实际输出", TodoCompleted}, {"a", "核实输入", TodoCompleted}}},
	}
	for _, step := range steps {
		turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest(step.id, step.name, step.args)}}
		turn = calls.next(t, ctx, false)
		last := turn.req.Messages[len(turn.req.Messages)-1]
		var reply struct {
			TodoPlan
			Error string `json:"error"`
		}
		if last.Role != "tool" || json.Unmarshal([]byte(last.Text), &reply) != nil || reply.Version != step.version || !reflect.DeepEqual(reply.Items, step.want) || (step.id == "stale") != (reply.Error == "conflict") {
			t.Fatalf("%s model receipt: %s", step.id, last.Text)
		}
		snap, err := s.RunSnapshot(ctx)
		if err != nil || snap.State != "Running" || snap.Version != r.Version || step.version == 0 && snap.TodoPlan != nil || step.version > 0 && (snap.TodoPlan == nil || snap.TodoPlan.Version != step.version || step.want != nil && !reflect.DeepEqual(snap.TodoPlan.Items, step.want)) {
			t.Fatal(step.id, snap, err)
		}
	}
	if tasks, err := e.Tasks().List(ctx, r.ID); err != nil || len(tasks) != 1 || tasks[0].ID != r.TaskID || tasks[0].State != "Running" || len(tasks[0].Evidence) != 0 {
		t.Fatal("checklist changed execution or evidence", tasks, err)
	}
	if children, err := e.Agents().List(ctx, r.TaskID); err != nil || len(children) != 0 {
		t.Fatal("checklist spawned an agent", children, err)
	}
	for _, b := range []string{"checkpoints", "instances", "jobs", "approvals"} {
		if entries, err := list[json.RawMessage](ctx, e, b); err != nil || len(entries) != 0 {
			t.Fatalf("unexpected %s: %d %v", b, len(entries), err)
		}
	}
	rows, err := list[callRow](ctx, e, "tool_calls")
	if err != nil || len(rows) != len(steps) {
		t.Fatal(len(rows), err)
	}
	for _, c := range rows {
		if c.Effect || c.EffectState != "" || c.ModelCallID == "" || c.TurnID == "" || c.ReviewID != "" || c.TaskID != r.TaskID {
			t.Fatalf("unexpected side effect for %s", c.ModelCallID)
		}
		replay, err := e.Tools().Call(ctx, r.TaskID, c.Call, Key(c.TurnID+"/"+c.ModelCallID))
		if err != nil || !reflect.DeepEqual(replay, c.Result) {
			t.Fatal("original model call did not replay its own result", c.ModelCallID, err)
		}
	}
	turn.answer <- core.Reply{Text: "核对完成"}
	res, err := e.Runs().Wait(ctx, r.ID)
	if err != nil || res.State != "Succeeded" || res.Message == nil {
		t.Fatal(res, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.DisplayTimelinePage(ctx, "", 1)
	if err != nil || page.Snapshot == nil || page.Snapshot.TodoPlan == nil || page.Snapshot.TodoPlan.Version != 3 || !reflect.DeepEqual(page.Snapshot.TodoPlan.Items, steps[len(steps)-1].want) {
		t.Fatal("restart lost final plan", page.Snapshot, err)
	}
	var versions []int64
	err = e.WatchRun(ctx, r.ID, 0, func(ev Event) error {
		if ev.Kind == "todo.updated" {
			var data TodoPlan
			if ev.TaskID != r.TaskID || json.Unmarshal(ev.Data, &data) != nil || len(data.Items) != 2 {
				return core.ErrInvalid
			}
			versions = append(versions, data.Version)
		}
		return nil
	})
	if err != nil || !slices.Equal(versions, []int64{1, 2, 3}) {
		t.Fatal("unexpected plan replay", versions, err)
	}
	fork, err := s.Fork(ctx, page.Messages[0].ForkPoint)
	if err != nil {
		t.Fatal(err)
	}
	if snap, err := fork.RunSnapshot(ctx); err != nil || snap.ID != "" || snap.TodoPlan != nil {
		t.Fatal("fork inherited writable checklist", snap, err)
	}
	next, err := s.Send(ctx, "next")
	if err != nil {
		t.Fatal(err)
	}
	turn = calls.next(t, ctx, false)
	if snap, err := s.RunSnapshot(ctx); err != nil || snap.ID != next.ID || snap.TodoPlan != nil {
		t.Fatal("new run inherited plan", snap, err)
	}
	turn.answer <- core.Reply{Text: "ok"}
	if _, err := e.Runs().Wait(ctx, next.ID); err != nil {
		t.Fatal(err)
	}
	snap, err := s.RunSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(snap.Session.Version)); err != nil {
		t.Fatal(err)
	}
	assertTodoDeleted(t, ctx, e, r)
	for _, c := range rows {
		if _, err := read[operation](ctx, e, "requests", c.TurnID+"/"+c.ModelCallID); !errors.Is(err, core.ErrNotFound) {
			t.Fatal("delete kept request", c.ModelCallID, err)
		}
		if _, err := e.Tools().Result(ctx, c.Result.CallID); !errors.Is(err, core.ErrNotFound) {
			t.Fatal("delete kept tool receipt", c.ModelCallID, err)
		}
	}
	t.Logf("SQLite replay versions=%v model calls=%d tasks=1 agents=0 evidence=0 checkpoints=0", versions, len(steps)+1)
}

func assertTodoDeleted(t *testing.T, ctx context.Context, e *Engine, r Run) {
	t.Helper()
	if _, err := read[any](ctx, e, todoPlanBucket, r.TaskID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("delete kept the checklist", err)
	}
	if rows, err := list[Event](ctx, e, "events:"+r.ID); err != nil || len(rows) != 0 {
		t.Fatal("delete kept events", len(rows), err)
	}
}
