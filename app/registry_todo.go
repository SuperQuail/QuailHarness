package app

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/superquail/quailharness/core"
)

func registerTodo(c appCatalog) {
	item := object(fields{
		"id":     describe(fields{"type": "string", "pattern": `^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`}, "Unique stable item ID. Keep it when editing or reordering."),
		"text":   describe(fields{"type": "string", "minLength": 1, "maxLength": 512}, "Short, non-blank description of one step."),
		"status": describe(fields{"type": "string", "enum": []string{"pending", "in_progress", "completed"}}, "Current progress of this step."),
	}, "id", "text", "status")
	c.add("todo_write", runTodo, managed, false, "Replace your ordered checklist for this run. Return the saved version and items. On conflict, read the plan again before editing.", object(fields{
		"expected_version": describe(fields{"type": "integer", "minimum": 0, "maximum": 9007199254740991}, "Version you read or last saved. Use zero for a new checklist."),
		"items":            describe(fields{"type": "array", "maxItems": 64, "items": item}, "Complete ordered list of steps. An empty array clears it."),
	}, "expected_version", "items"), core.ToolRules{Check: checkTodoItems})
	c.add("todo_list", runTodo, managed, false, "Read your current run's checklist and version. A new run starts at version zero with no steps.", object(fields{}), core.ToolRules{})
}

func checkTodoItems(input map[string]any) (string, string) {
	items, _ := input["items"].([]any)
	seen := make(map[string]bool, len(items))
	for _, value := range items {
		item, _ := value.(map[string]any)
		id, _ := item["id"].(string)
		text, _ := item["text"].(string)
		if seen[id] {
			return "items", "Use a different ID for each step."
		}
		if strings.TrimSpace(text) == "" || strings.ContainsFunc(text, unicode.IsControl) {
			return "items", "Use non-blank step descriptions without control characters."
		}
		seen[id] = true
	}
	return "", ""
}

func isTodo(name string) bool { return name == "todo_write" || name == "todo_list" }

func todoRoot(t taskRow, r Run) bool {
	return t.Scope != "" && t.Role == "main" && t.ParentID == "" && t.InstanceID == "" && !t.SummaryOnly &&
		t.ID == r.TaskID && t.RunID == r.ID && t.SessionID == r.SessionID
}

// Authorization is based on the pinned model and task. A hidden client
// button or an SDK caller knowing the current schema grants nothing.
func (e *Engine) checkTodoModel(ctx context.Context, t taskRow) error {
	m, err := e.resolveModel(ctx, t.ModelID)
	if err != nil {
		return err
	}
	if !core.SupportsTools(m) {
		return core.ErrDenied
	}
	return nil
}

// Ordinary calls use the same transaction as tool.call's idempotency key.
// A host may require confirmation, in which case the approved call comes
// through the registered handler after the grant has been checked.
func runTodo(e *Engine, ctx context.Context, t taskRow, row callRow) (json.RawMessage, error) {
	if err := e.checkTodoModel(ctx, t); err != nil {
		return nil, err
	}
	var data json.RawMessage
	err := e.update(ctx, func(tx Transaction) error {
		current, _, err := e.dispatchTask(tx, row)
		if err != nil {
			return err
		}
		if current.ModelID != t.ModelID {
			return core.ErrDenied
		}
		r, err := get[runRow](tx, "runs", current.RunID)
		if err != nil {
			return err
		}
		data, err = applyTodo(tx, current, &r, row.Call)
		return err
	})
	return data, err
}

func applyTodo(tx Transaction, t taskRow, r *runRow, call core.ToolCall) (json.RawMessage, error) {
	if !todoRoot(t, r.Run) || !hasRef(t.Tools, call.Tool) || approvalStateChange(t, *r) != "" {
		return nil, core.ErrDenied
	}
	s, err := sessionView(tx, r.SessionID)
	if err != nil {
		return nil, err
	}
	if s.Scope != t.Scope || s.Busy != r.ID || !s.InternalHistory || s.Temporary || !hasRef(s.Main, call.Tool) {
		return nil, core.ErrDenied
	}
	plan, err := readTodoPlan(tx, r.ID, r.TaskID)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		plan = &TodoPlan{Items: []TodoItem{}}
	}
	if call.Tool.Name == "todo_list" {
		return raw(plan), nil
	}
	var in struct {
		Expected int64      `json:"expected_version"`
		Items    []TodoItem `json:"items"`
	}
	if err := json.Unmarshal(call.Args, &in); err != nil {
		return nil, core.ErrInvalid
	}
	if in.Expected != plan.Version {
		return raw(fields{"error": "conflict", "version": plan.Version}), core.ErrConflict
	}
	next := TodoPlan{Version: plan.Version + 1, Items: in.Items}
	if err := saveTodoPlan(tx, r, next); err != nil {
		return nil, err
	}
	return raw(next), nil
}
