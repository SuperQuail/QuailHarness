package app

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/superquail/quailharness/core"
)

func seedManualTasks(t *testing.T) (*Engine, taskRow) {
	t.Helper()
	e, err := Open(t.Context(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	root := taskRow{Task: Task{ID: "root", RunID: "r", State: "Running", Version: 1}, Role: "main", Attempt: 1}
	run := runRow{Run: Run{ID: "r", TaskID: root.ID, State: "Running", Version: 1}}
	if err := e.update(t.Context(), func(tx Transaction) error {
		if err := put(tx, "runs", run.ID, run); err != nil {
			return err
		}
		return put(tx, "tasks", root.ID, root)
	}); err != nil {
		t.Fatal(err)
	}
	return e, root
}

func TestManualTaskTreeAndProgress(t *testing.T) {
	e, root := seedManualTasks(t)
	ctx := t.Context()
	spec := TaskSpec{ParentID: root.ID, Goal: "reproduce", Criteria: []string{"record result"}}
	first, err := e.Tasks().Create(ctx, spec, Key("one"))
	if err != nil {
		t.Fatal(err)
	}
	replay, err := e.Tasks().Create(ctx, spec, Key("one"))
	if err != nil || replay.ID != first.ID {
		t.Fatal(err, replay)
	}
	blocked, err := e.Tasks().Create(ctx, TaskSpec{ParentID: root.ID, Goal: "fix", Dependencies: []string{first.ID}})
	if err != nil || blocked.WaitReason != "dependencies" || blocked.State != "Queued" {
		t.Fatal(err, blocked)
	}
	tree, err := e.Tasks().List(ctx, root.RunID)
	if err != nil || len(tree) != 3 || tree[0].ID != root.ID {
		t.Fatal(err, tree)
	}
	note := Progress{TaskID: first.ID, Note: "succeeded"}
	if _, err := e.Tasks().Update(ctx, note); !errors.Is(err, core.ErrVersionRequired) {
		t.Fatal(err)
	}
	updated, err := e.Tasks().Update(ctx, note, Expect(first.Version))
	if err != nil || updated.State != "Running" || updated.Version != first.Version+1 {
		t.Fatal(err, updated)
	}
	if _, err := e.Tasks().Update(ctx, note, Expect(first.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := e.Tasks().Retry(ctx, first.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	events, err := list[Event](ctx, e, "events:"+root.RunID)
	if err != nil || len(events) != 3 || events[2].Kind != "task.progress" {
		t.Fatal(err, events)
	}
}

func TestManualTaskRetryNoUnknownEffects(t *testing.T) {
	e, root := seedManualTasks(t)
	ctx := t.Context()
	task, err := e.Tasks().Create(ctx, TaskSpec{ParentID: root.ID, Goal: "retry me"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.update(ctx, func(tx Transaction) error {
		row, err := get[taskRow](tx, "tasks", task.ID)
		if err != nil {
			return err
		}
		row.State = "Failed"
		if err := put(tx, "tasks", task.ID, row); err != nil {
			return err
		}
		return put(tx, "tool_calls", "unknown", callRow{TaskID: task.ID, Result: core.ToolResult{State: "Unknown"}})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tasks().Retry(ctx, task.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if err := e.update(ctx, func(tx Transaction) error {
		return put(tx, "tool_calls", "unknown", callRow{TaskID: task.ID, Result: core.ToolResult{State: "Failed"}})
	}); err != nil {
		t.Fatal(err)
	}
	attempt, err := e.Tasks().Retry(ctx, task.ID, Key("retry"))
	if err != nil || attempt.Number != 2 || attempt.TaskID != task.ID {
		t.Fatal(err, attempt)
	}
	again, err := e.Tasks().Retry(ctx, task.ID, Key("retry"))
	if err != nil || again != attempt {
		t.Fatal(err, again)
	}
}

func TestManualTaskToolOnlyDescendants(t *testing.T) {
	e, root := seedManualTasks(t)
	ctx := t.Context()
	run := func(caller taskRow, name string, args any) (json.RawMessage, error) {
		return e.taskTool(ctx, caller, core.ToolCall{Tool: core.ToolRef{Name: name, Version: "1"}, Args: raw(args)})
	}
	data, err := run(root, "task_create", map[string]string{"objective": "analyze"})
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		ID      string `json:"task_id"`
		Version int64
	}
	if err := json.Unmarshal(data, &created); err != nil || created.ID == "" || created.Version != 1 {
		t.Fatal(err, string(data))
	}
	child, err := read[taskRow](ctx, e, "tasks", created.ID)
	if err != nil || child.Role != "" || len(child.Tools) != 0 {
		t.Fatal(err, child)
	}
	if _, err := run(child, "task_list", map[string]string{"task_id": root.ID}); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := run(child, "task_update", map[string]any{"task_id": root.ID, "expected_version": 1, "progress": "forged"}); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := run(root, "task_update", map[string]any{"task_id": child.ID, "expected_version": 1, "progress": "ok"}); err != nil {
		t.Fatal(err)
	}
	detail, err := e.Tasks().Get(ctx, child.ID)
	if err != nil || detail.Note != "ok" {
		t.Fatal(err, detail)
	}
}
