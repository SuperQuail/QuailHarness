package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/superquail/quailharness/app/internal/store/ent/event"
	"github.com/superquail/quailharness/core"
)

// ContextUsage describes one model request, independent of the billing ledger
// and the session's calibration anchor. Version is local to the task.
type ContextUsage struct {
	Version    int64              `json:"version"`
	RequestID  string             `json:"requestID"`
	TurnID     string             `json:"turnID"`
	ModelID    string             `json:"modelID"`
	UsedTokens int                `json:"usedTokens"`
	Window     int                `json:"window"`
	Reserve    int                `json:"reserve"`
	Soft       int                `json:"soft"`
	Hard       int                `json:"hard"`
	Source     ContextUsageSource `json:"source"`
	Compacting bool               `json:"compacting"`
}

type ContextUsageSource string

const (
	ContextEstimate   ContextUsageSource = "estimate"
	ContextCalibrated ContextUsageSource = "calibrated"
	ContextUpperBound ContextUsageSource = "upper_bound"
	ContextMeasured   ContextUsageSource = "measured"
)

type TodoStatus string

const (
	TodoPending    TodoStatus = "pending"
	TodoInProgress TodoStatus = "in_progress"
	TodoCompleted  TodoStatus = "completed"
)

type TodoItem struct {
	ID     string     `json:"id"`
	Text   string     `json:"text"`
	Status TodoStatus `json:"status"`
}

// TodoPlan is the root task's ordered checklist. Its version is independent
// of both the run control version and the task's context usage version.
type TodoPlan struct {
	Version int64      `json:"version"`
	Items   []TodoItem `json:"items"`
}

// RunSnapshot is a single read of the session, selected run and root records.
// A new session has a zero Run. A missing component has no value to display.
type RunSnapshot struct {
	Run
	Session      SessionInfo
	ContextUsage *ContextUsage
	TodoPlan     *TodoPlan
}

const (
	contextUsageBucket = "context_usage"
	todoPlanBucket     = "todo_plans"
)

type taskRecord[T any] struct {
	RunID, TaskID string
	Value         T
}

func taskValue[T any](r Reader, bucket, runID, taskID string) (*T, error) {
	row, err := get[taskRecord[T]](r, bucket, taskID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.RunID != runID || row.TaskID != taskID {
		return nil, core.ErrConflict
	}
	return &row.Value, nil
}

func readContextUsage(r Reader, runID, taskID string) (*ContextUsage, error) {
	return taskValue[ContextUsage](r, contextUsageBucket, runID, taskID)
}

func readTodoPlan(r Reader, runID, taskID string) (*TodoPlan, error) {
	return taskValue[TodoPlan](r, todoPlanBucket, runID, taskID)
}

// Call these from the producer's transaction with its current run row. Do
// not bump the control version for a display-only change. emit persists the
// advanced cursor together with the event, or the transaction rolls back.
func saveContextUsage(tx Transaction, r *runRow, taskID string, usage ContextUsage) error {
	if taskID == "" || r.ID == "" {
		return core.ErrInvalid
	}
	if taskID != r.TaskID {
		t, err := get[Task](tx, "tasks", taskID)
		if err != nil {
			return err
		}
		if t.ID != taskID || t.RunID != r.ID {
			return core.ErrDenied
		}
	}
	prev, err := readContextUsage(tx, r.ID, taskID)
	if err != nil {
		return err
	}
	if usage.Version < 1 || prev != nil && usage.Version <= prev.Version {
		return core.ErrConflict
	}
	if err := put(tx, contextUsageBucket, taskID, taskRecord[ContextUsage]{r.ID, taskID, usage}); err != nil {
		return err
	}
	return emit(tx, r, Event{Kind: "context.usage", TaskID: taskID, TurnID: usage.TurnID, Data: raw(usage)})
}

func saveTodoPlan(tx Transaction, r *runRow, plan TodoPlan) error {
	if r.TaskID == "" || r.ID == "" {
		return core.ErrInvalid
	}
	prev, err := readTodoPlan(tx, r.ID, r.TaskID)
	if err != nil {
		return err
	}
	if plan.Version < 1 || prev != nil && plan.Version <= prev.Version {
		return core.ErrConflict
	}
	if plan.Items == nil {
		plan.Items = []TodoItem{}
	}
	if err := put(tx, todoPlanBucket, r.TaskID, taskRecord[TodoPlan]{r.ID, r.TaskID, plan}); err != nil {
		return err
	}
	return emit(tx, r, Event{Kind: "todo.updated", TaskID: r.TaskID, Data: raw(plan)})
}

func (e *Engine) runSnapshot(r Reader, row sessionRow) (RunSnapshot, error) {
	info := e.sessionInfo(row)
	if info.HistoryOnly {
		return RunSnapshot{}, ErrHistoryOnly
	}
	var err error
	info.AccessMode, err = scopedMode(r, row.Scope, limitMode(e.cfg.Mode, row.AccessMode))
	if err != nil {
		return RunSnapshot{}, err
	}
	snap := RunSnapshot{Session: info}
	if _, sql := r.(sqlReader); sql {
		snap.Run, err = latestSessionRun(r, row.ID, row.Busy)
	} else {
		id := row.Busy
		if id == "" {
			id, err = get[string](r, lastRunBucket, row.ID)
			if errors.Is(err, core.ErrNotFound) {
				return snap, nil
			}
			if err != nil {
				return RunSnapshot{}, err
			}
		}
		snap.Run, err = runHeader(r, id)
		if err == nil && snap.ID != id {
			return RunSnapshot{}, core.ErrConflict
		}
	}
	if err != nil || snap.ID == "" {
		return snap, err
	}
	if snap.SessionID != row.ID || snap.TaskID == "" || snap.Cursor < 0 || snap.Version < 1 {
		return RunSnapshot{}, core.ErrConflict
	}
	snap.ContextUsage, err = readContextUsage(r, snap.ID, snap.TaskID)
	if err != nil {
		return RunSnapshot{}, err
	}
	snap.TodoPlan, err = readTodoPlan(r, snap.ID, snap.TaskID)
	return snap, err
}

// RunSnapshot reads no transcript or event history. Hosts loading messages
// use TimelinePage.Snapshot instead, which also shares the page transaction.
func (s *Session) RunSnapshot(ctx context.Context) (RunSnapshot, error) {
	s.mu.Lock()
	id, scope, only := s.ID, s.Scope, s.HistoryOnly
	s.mu.Unlock()
	if only {
		return RunSnapshot{}, ErrHistoryOnly
	}
	var snap RunSnapshot
	err := s.e.store.View(ctx, func(r Reader) error {
		row, err := sessionView(r, id)
		if err != nil {
			return err
		}
		if row.Scope != scope {
			return core.ErrDenied
		}
		snap, err = s.e.runSnapshot(r, row)
		return err
	})
	if err != nil {
		return RunSnapshot{}, err
	}
	return snap, nil
}

// RunUpdatesOnly reports whether every event in (after, through] can be
// applied directly by a subscriber. Missing events never suppress a refresh.
func (e *Engine) RunUpdatesOnly(ctx context.Context, runID string, after, through int64) (bool, error) {
	if !validIndexID(runID) || after < 0 || through <= after {
		return false, core.ErrInvalid
	}
	var only bool
	err := e.store.View(ctx, func(r Reader) error {
		if db, ok := r.(sqlReader); ok {
			n, err := db.tx.Client.Event.Query().Where(event.RunIDEQ(runID), event.SeqGT(after), event.SeqLTE(through),
				event.KindIn("context.usage", "todo.updated")).Count(ctx)
			only = int64(n) == through-after
			return err
		}
		for after < through {
			after++
			ev, err := get[Event](r, "events:"+runID, fmt.Sprintf("%020d", after))
			if err != nil || ev.RunID != runID || !ev.Persistent || ev.Seq != after || ev.Kind != "context.usage" && ev.Kind != "todo.updated" {
				return err
			}
		}
		only = true
		return nil
	})
	return only && err == nil, err
}
