package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

func (s tasksService) Get(ctx context.Context, id string) (Task, error) {
	var task Task
	err := s.store.View(ctx, func(tx Reader) error {
		t, err := get[taskRow](tx, "tasks", id)
		if err != nil {
			return err
		}
		if t.InstanceID != "" && !terminal(t.State) {
			run, er := runHeader(tx, t.RunID)
			if er != nil {
				return er
			}
			t.projectChildState(run.State)
		} else if t.Role == "main" && t.Goal == "" && terminal(t.State) {
			run, er := get[runRow](tx, "runs", t.RunID)
			if er != nil {
				return er
			}
			t.Goal = run.Input.Text
		}
		task = t.Task
		return nil
	})
	return task, err
}

func (t *taskRow) projectChildState(runState string) {
	if t.InstanceID == "" || terminal(t.State) {
		return
	}
	t.State = visibleChildState(t.State, runState, t.Cancel)
	if t.State == "CancelRequested" {
		t.WaitReason = ""
	}
}

// Return parents before their children. Rows are sorted by id by the store
// adapter, so siblings have a stable order across reloads.
func (s tasksService) List(ctx context.Context, runID string) ([]Task, error) {
	var out []Task
	err := s.store.View(ctx, func(r Reader) error {
		run, err := get[runRow](r, "runs", runID)
		if err != nil {
			return err
		}
		ts, err := rows[taskRow](r, "tasks")
		if err != nil {
			return err
		}
		children := map[string][]Task{}
		for _, t := range ts {
			if t.RunID == run.ID {
				if t.ID == run.TaskID && len(run.Transcript) > 0 {
					t.Goal = run.Input.Text
				}
				t.projectChildState(run.State)
				children[t.ParentID] = append(children[t.ParentID], t.Task)
			}
		}
		out = append(out, children[""]...)
		for i := 0; i < len(out); i++ {
			out = append(out, children[out[i].ID]...)
		}
		return nil
	})
	return out, err
}

// A manual task tracks progress only. It never starts a model, copies a
// parent's tool catalog, or occupies a child-agent worker slot.
func (s tasksService) Create(ctx context.Context, input TaskSpec, opts ...Option) (Task, error) {
	if strings.TrimSpace(input.Goal) == "" || input.ParentID == "" {
		return Task{}, core.ErrInvalid
	}
	return mutate(ctx, s.Engine, "task.create", input, opts, func(tx Transaction, o Option) (Task, error) {
		parent, err := get[taskRow](tx, "tasks", input.ParentID)
		if err != nil {
			return Task{}, err
		}
		run, err := get[runRow](tx, "runs", parent.RunID)
		if err != nil {
			return Task{}, err
		}
		if run.State != "Running" || parent.State != "Running" || parent.Cancel {
			return Task{}, core.ErrConflict
		}
		if o.version != 0 && parent.Version != o.version {
			return Task{}, core.ErrConflict
		}
		task := Task{ID: uid(), RunID: run.ID, ParentID: parent.ID, Goal: input.Goal, Criteria: input.Criteria,
			Dependencies: input.Dependencies, State: "Running", Version: 1}
		for i, depID := range input.Dependencies {
			if depID == "" || depID == parent.ID || slices.Contains(input.Dependencies[:i], depID) {
				return Task{}, core.ErrInvalid
			}
			dep, err := get[taskRow](tx, "tasks", depID)
			if err != nil {
				return Task{}, err
			}
			if dep.RunID != parent.RunID {
				return Task{}, core.ErrDenied
			}
			if dep.State != "Succeeded" {
				task.State = "Queued"
				task.WaitReason = "dependencies"
			}
		}
		t := taskRow{Task: task, SessionID: parent.SessionID, Scope: parent.Scope, Mode: parent.Mode, Attempt: 1}
		if err := put(tx, "tasks", t.ID, t); err != nil {
			return Task{}, err
		}
		if err := recordManualAttempt(tx, t); err != nil {
			return Task{}, err
		}
		return task, emit(tx, &run, Event{Kind: "task.created", TaskID: t.ID, InstanceID: parent.InstanceID, Data: raw(task)})
	})
}

func (s tasksService) Update(ctx context.Context, input Progress, opts ...Option) (Task, error) {
	if input.TaskID == "" || strings.TrimSpace(input.Note) == "" {
		return Task{}, core.ErrInvalid
	}
	return mutate(ctx, s.Engine, "task.update", input, opts, func(tx Transaction, o Option) (Task, error) {
		t, err := get[taskRow](tx, "tasks", input.TaskID)
		if err != nil {
			return Task{}, err
		}
		if err := requireVersion(o, t.Version); err != nil {
			return Task{}, err
		}
		run, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return Task{}, err
		}
		if terminal(t.State) || t.Cancel || run.State != "Running" {
			return Task{}, core.ErrConflict
		}
		if t.WaitReason == "dependencies" {
			ready := true
			for _, id := range t.Dependencies {
				dep, err := get[taskRow](tx, "tasks", id)
				if err != nil {
					return Task{}, err
				}
				if dep.State != "Succeeded" {
					ready = false
					break
				}
			}
			if ready {
				t.State = "Running"
				t.WaitReason = ""
			}
		}
		t.Note = input.Note
		t.Version++
		if err := put(tx, "tasks", t.ID, t); err != nil {
			return Task{}, err
		}
		return t.Task, emit(tx, &run, Event{Kind: "task.progress", InstanceID: t.InstanceID, TaskID: t.ID, Data: raw(t.Task)})
	})
}

// TaskCompletion closes one manual task in a running conversation. Evidence
// must identify a concrete observation, a checked source or a failure record.
type TaskCompletion struct {
	TaskID, State, Note string
	Evidence            []string
}

func (e *Engine) FinishTask(ctx context.Context, in TaskCompletion, opts ...Option) (Task, error) {
	if in.TaskID == "" || (in.State != "Succeeded" && in.State != "Failed") || strings.TrimSpace(in.Note) == "" || len(in.Evidence) == 0 {
		return Task{}, core.ErrInvalid
	}
	for _, item := range in.Evidence {
		if strings.TrimSpace(item) == "" {
			return Task{}, core.ErrInvalid
		}
	}
	return mutate(ctx, e, "task.finish", in, opts, func(tx Transaction, o Option) (Task, error) {
		t, err := get[taskRow](tx, "tasks", in.TaskID)
		if err != nil {
			return Task{}, err
		}
		if err = requireVersion(o, t.Version); err != nil {
			return Task{}, err
		}
		if t.Role != "" || t.InstanceID != "" {
			return Task{}, core.ErrDenied
		}
		run, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return Task{}, err
		}
		if t.State != "Running" || t.Cancel || run.State != "Running" {
			return Task{}, core.ErrConflict
		}
		t.State = in.State
		t.Note = in.Note
		t.Evidence = slices.Clone(in.Evidence)
		t.Version++
		if err = put(tx, "tasks", t.ID, t); err != nil {
			return Task{}, err
		}
		if err = recordManualAttempt(tx, t); err != nil {
			return Task{}, err
		}
		if err = emit(tx, &run, Event{Kind: "task.finished", TaskID: t.ID, Data: raw(t.Task)}); err != nil {
			return Task{}, err
		}
		if t.State == "Succeeded" {
			err = activateDependents(tx, &run, t.ID)
		}
		return t.Task, err
	})
}

func recordManualAttempt(tx Transaction, t taskRow) error {
	attempt := Attempt{ID: attemptKey(t), TaskID: t.ID, Number: t.Attempt, State: t.State}
	return put(tx, "attempts", attempt.ID, attempt)
}

func activateDependents(tx Transaction, run *runRow, finished string) error {
	tasks, err := rows[taskRow](tx, "tasks")
	if err != nil {
		return err
	}
	states := make(map[string]string)
	for _, task := range tasks {
		if task.RunID == run.ID {
			states[task.ID] = task.State
		}
	}
	for _, task := range tasks {
		if task.RunID != run.ID || task.Role != "" || task.State != "Queued" || task.WaitReason != "dependencies" || !slices.Contains(task.Dependencies, finished) {
			continue
		}
		if slices.ContainsFunc(task.Dependencies, func(id string) bool { return states[id] != "Succeeded" }) {
			continue
		}
		task.State = "Running"
		task.WaitReason = ""
		task.Version++
		if err = put(tx, "tasks", task.ID, task); err != nil {
			return err
		}
		if err = recordManualAttempt(tx, task); err != nil {
			return err
		}
		if err = emit(tx, run, Event{Kind: "task.ready", TaskID: task.ID, Data: raw(task.Task)}); err != nil {
			return err
		}
	}
	return nil
}

func retryChild(tx Transaction, t taskRow, run runRow, limit int) error {
	if t.InstanceID == "" || t.ID == run.TaskID {
		return core.ErrUnsupported
	}
	if t.State != "Failed" {
		return core.ErrConflict
	}
	parent, err := get[taskRow](tx, "tasks", t.ParentID)
	if err != nil {
		return err
	}
	if parent.State != "Running" || parent.Cancel || parent.RunID != run.ID {
		return core.ErrConflict
	}
	child, err := get[childRow](tx, "instances", t.InstanceID)
	if err != nil {
		return err
	}
	if child.Delivered || child.State != t.State || child.TaskID != t.ID || !slices.Contains(parent.Children, child.ID) {
		return core.ErrConflict
	}
	frame, err := get[executionFrame](tx, "frames", parent.ID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	if frame.Delivered[child.ID] {
		return core.ErrConflict
	}
	if deadline := taskDeadline(run, t); !deadline.IsZero() && !now().Before(deadline) {
		return core.ErrBudgetExceeded
	}
	if run.Limits.Calls > 0 && run.Result.Usage.Calls >= run.Limits.Calls || t.Budget.Calls > 0 && t.Consumed.Calls >= t.Budget.Calls {
		return core.ErrBudgetExceeded
	}
	all, err := rows[childRow](tx, "instances")
	if err != nil {
		return err
	}
	_, active, siblings := childCounts(all, run.ID, parent.ID)
	if active >= limit {
		return core.ErrLimit
	}
	if siblings > 0 && t.Mode != core.ReadOnly && hasWrites(t.Tools) && t.Workspace.ID == "" {
		return core.ErrDenied
	}
	child.Result = ChildResult{}
	child.FinishedSeq, child.CancelOrigin = 0, ""
	child.Report = nil
	child.State = "Running"
	if err = tx.Delete("frames", t.ID); err != nil {
		return err
	}
	return put(tx, "instances", child.ID, child)
}

func (s tasksService) Retry(ctx context.Context, id string, opts ...Option) (Attempt, error) {
	var launch bool
	result, err := mutate(ctx, s.Engine, "task.retry", id, opts, func(tx Transaction, o Option) (Attempt, error) {
		t, err := get[taskRow](tx, "tasks", id)
		if err != nil {
			return Attempt{}, err
		}
		if o.version != 0 && o.version != t.Version {
			return Attempt{}, core.ErrConflict
		}
		if t.State != "Failed" && t.State != "Cancelled" && t.State != "Partial" {
			return Attempt{}, core.ErrConflict
		}
		run, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return Attempt{}, err
		}
		if run.State != "Running" {
			return Attempt{}, core.ErrConflict
		}
		calls, err := rows[callRow](tx, "tool_calls")
		if err != nil {
			return Attempt{}, err
		}
		for _, c := range calls {
			if c.TaskID != id {
				continue
			}
			switch c.Result.State {
			case "Unknown", "Running", "Pending":
				return Attempt{}, core.ErrConflict
			}
			if t.Role != "" && (c.Effect || WriteTool(c.Call.Tool.Name)) && c.Result.State != "Denied" {
				return Attempt{}, core.ErrConflict
			}
		}
		if t.Role != "" {
			if err = s.checkRunOwner(tx, t.RunID); err != nil {
				return Attempt{}, err
			}
			t.Mode, err = s.attemptMode(tx, t)
			if err != nil {
				return Attempt{}, err
			}
			if err = retryChild(tx, t, run, s.cfg.MaxParallel); err != nil {
				return Attempt{}, err
			}
			launch = true
		}
		t.Attempt++
		if t.Role == "" {
			t.Started = now()
		}
		t.State = "Running"
		t.Note = ""
		t.CheckpointID = ""
		t.Evidence = nil
		t.Cancel = false
		t.WaitReason = ""
		t.Version++
		attempt := Attempt{ID: attemptKey(t), TaskID: t.ID, Number: t.Attempt, State: t.State}
		if launch {
			if err = checkPools(tx, run, &t, true); err != nil {
				return Attempt{}, err
			}
		}
		if err := put(tx, "tasks", t.ID, t); err != nil {
			return Attempt{}, err
		}
		if t.Role == "" {
			if err := recordManualAttempt(tx, t); err != nil {
				return Attempt{}, err
			}
		}
		return attempt, emit(tx, &run, Event{Kind: "task.retry", TaskID: t.ID, InstanceID: t.InstanceID, Data: raw(attempt)})
	})
	if err != nil {
		return Attempt{}, err
	}
	if launch {
		// The first worker commits its terminal state just before detaching.
		// Join that short interval rather than dropping a retry on a busy ID.
		if _, err := waitUntil(s.ctx, s.Engine, func() (struct{}, bool, error) {
			s.mu.Lock()
			active := s.workers[id] != nil
			s.mu.Unlock()
			return struct{}{}, !active, nil
		}); err != nil {
			return Attempt{}, err
		}
		s.launch(id)
	}
	return result, nil
}

func taskForModel(t Task) map[string]any {
	return map[string]any{
		"task_id": t.ID, "parent_id": t.ParentID, "objective": t.Goal,
		"criteria": t.Criteria, "dependencies": t.Dependencies, "evidence": t.Evidence,
		"state": t.State, "wait_reason": t.WaitReason, "progress": t.Note, "version": t.Version,
	}
}

// Model calls operate only on the current task and its descendants. In
// particular a child can neither inspect nor mutate a sibling by guessing ids.
func (e *Engine) taskTool(ctx context.Context, t taskRow, call core.ToolCall) (json.RawMessage, error) {
	var in struct {
		Objective, State, Progress string
		Criteria, Dependencies     []string
		TaskID                     string `json:"task_id"`
		Expected                   int64  `json:"expected_version"`
	}
	if err := json.Unmarshal(call.Args, &in); err != nil {
		return nil, core.ErrInvalid
	}
	all, err := e.Tasks().List(ctx, t.RunID)
	if err != nil {
		return nil, err
	}
	visible := map[string]bool{t.ID: true}
	var tasks []Task
	for _, task := range all {
		if visible[task.ParentID] {
			visible[task.ID] = true
		}
		if visible[task.ID] && (in.State == "" || in.State == task.State) {
			tasks = append(tasks, task)
		}
	}
	switch call.Tool.Name {
	case "task_create":
		for _, id := range in.Dependencies {
			if !visible[id] {
				return nil, core.ErrDenied
			}
		}
		task, err := e.Tasks().Create(ctx, TaskSpec{ParentID: t.ID, Goal: in.Objective, Criteria: in.Criteria, Dependencies: in.Dependencies})
		if err != nil {
			return nil, err
		}
		return json.Marshal(taskForModel(task))
	case "task_list":
		if in.TaskID == "" {
			results := make([]map[string]any, 0, len(tasks))
			for _, task := range tasks {
				results = append(results, taskForModel(task))
			}
			return json.Marshal(results)
		}
		if !visible[in.TaskID] {
			return nil, core.ErrDenied
		}
		for _, task := range tasks {
			if task.ID == in.TaskID {
				return json.Marshal(taskForModel(task))
			}
		}
		return nil, core.ErrNotFound
	case "task_update":
		if !visible[in.TaskID] {
			return nil, core.ErrDenied
		}
		task, err := e.Tasks().Update(ctx, Progress{TaskID: in.TaskID, Note: in.Progress}, Expect(in.Expected))
		if err != nil {
			return nil, err
		}
		return json.Marshal(taskForModel(task))
	default:
		return nil, core.ErrUnsupported
	}
}
