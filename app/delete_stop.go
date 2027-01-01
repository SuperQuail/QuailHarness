package app

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/superquail/quailharness/core"
)

const deleteStopReason = "user confirmed session deletion"

// deleteWork is transient. Keep process references and task contents out of
// the preview, including its persisted token record.
type deleteWork struct {
	reasons         map[string]bool
	run             runRow
	tasks           map[string]taskRow
	jobs            []jobRow
	calls, bindings []string
	controls        []string
	children        map[string]bool
	invalid         bool
	running         bool
	unknownJob      bool
	stop            *deleteStop
	unconfirmed     string
}

// Bind identities even for finished work. A new turn (including a failed
// compaction), child attempt or job may start and finish during the wait.
func (w *deleteWork) bind(fields ...any) {
	w.bindings = append(w.bindings, string(raw(fields)))
}

func (w *deleteWork) snapshot() string {
	slices.Sort(w.bindings)
	return digest(raw(w.bindings))
}

// Child controls and job state can change without advancing the run version.
// Bind them before dispatch only, since cancellation itself changes them.
func (w *deleteWork) control(fields ...any) {
	w.controls = append(w.controls, string(raw(fields)))
}

func (w *deleteWork) revision(owner string) string {
	run := w.run
	slices.Sort(w.controls)
	return digest(raw([]any{owner, run.Version, run.State, run.WaitReason, run.QuestionID, run.ApprovalID, w.controls, w.running}))
}

// Snapshot survives cancellation. Revision also binds the mutable control
// state before requesting cancellation, without depending on streaming events.
type deleteStop struct {
	Snapshot, Revision string
	RunID              string
	Tasks, Calls       []string
	Jobs               map[string]string
}

func (s *deleteStop) matches(other *deleteStop) bool {
	return other != nil && s.Snapshot == other.Snapshot && s.Revision == other.Revision && s.RunID == other.RunID &&
		slices.Equal(s.Tasks, other.Tasks) && slices.Equal(s.Calls, other.Calls) && maps.Equal(s.Jobs, other.Jobs)
}

func (e *Engine) previewStop(tx Reader, session deletionHeader, w *deleteWork, owner string) (*deleteStop, error) {
	run := w.run
	stop := &deleteStop{RunID: run.ID, Snapshot: w.snapshot(), Revision: w.revision(owner), Calls: w.calls}
	slices.Sort(stop.Calls)
	if run.ID != "" {
		root := w.tasks[run.TaskID]
		if run.State != "Running" && run.State != "CancelRequested" ||
			root.Role != "main" || root.ParentID != "" || root.InstanceID != "" {
			return nil, nil
		}
		for id, task := range w.tasks {
			if id != run.TaskID && (task.InstanceID == "" || !slices.Contains(w.tasks[task.ParentID].Children, task.InstanceID)) {
				return nil, nil
			}
			stop.Tasks = append(stop.Tasks, id)
		}
		slices.Sort(stop.Tasks)
	}
	if len(w.jobs) > 0 {
		stop.Jobs = make(map[string]string, len(w.jobs))
		for _, job := range w.jobs {
			if _, _, err := e.deleteJobOwner(tx, session.ID, job); err != nil {
				if errors.Is(err, core.ErrDenied) || errors.Is(err, core.ErrNotFound) {
					return nil, nil
				}
				return nil, err
			}
			stop.Jobs[job.ID] = jobGeneration(job)
		}
	}
	return stop, nil
}

// Use the original launch task, workspace and permission ceiling. A later
// turn, a foreign managed process or a job ID alone cannot confer ownership.
func (e *Engine) deleteJobOwner(tx Reader, sid string, job jobRow) (taskRow, core.AccessMode, error) {
	var t taskRow
	_, remote := e.cfg.Runner.(fixedRunner)
	if remote || e.cfg.Runner == nil || job.NodeID != localNodeID || job.ID == "" || job.ProcessRef == "" ||
		job.State != "Running" && job.State != "StopRequested" || !job.Managed && job.ProcessRef == job.ID ||
		job.Managed && e.owner != nil && job.OwnerID != e.owner.ID || job.OwnerID != "" && e.owner == nil {
		return t, "", core.ErrDenied
	}
	call, err := get[callRow](tx, "tool_calls", job.CallID)
	if err != nil {
		return t, "", err
	}
	t, err = get[taskRow](tx, "tasks", call.TaskID)
	if err != nil {
		return t, "", err
	}
	run, err := get[runRow](tx, "runs", call.RunID)
	if err != nil {
		return t, "", err
	}
	if run.ID != call.RunID || run.SessionID != sid || t.ID != call.TaskID || t.RunID != run.ID || t.SessionID != sid || call.Result.CallID != job.CallID {
		return t, "", core.ErrDenied
	}
	allowed, err := e.mayUseJob(tx, t, job)
	if err != nil {
		return t, "", err
	}
	mode, err := e.attemptMode(tx, t)
	if err != nil {
		return t, "", err
	}
	if !allowed || mode == core.ReadOnly || !e.canManageJobs(t, job.TTY) {
		return t, "", core.ErrDenied
	}
	return t, mode, nil
}

// Only the transaction that first fixed the selection may send a stop. The
// durable CancelRequested transition also wakes workers in other processes.
func (e *Engine) waitDeleteStops(ctx context.Context, token string, pending []deletePreviewItem, first bool) error {
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if first {
		for _, item := range pending {
			for _, task := range item.Stop.Tasks {
				e.stopTask(task)
			}
		}
	}
	// Send managed stops before waiting for any one watcher's exit receipt.
	// On dispatch failure the final occupancy check keeps the job visible.
	failed := map[string]bool{}
	if first {
		for _, item := range pending {
			for id, generation := range item.Stop.Jobs {
				failed[id] = e.stopDeleteJob(wait, item, id, generation) != nil
			}
		}
	}
	for _, item := range pending {
		for id := range item.Stop.Jobs {
			if failed[id] {
				continue
			}
			if err := e.waitDeleteItem(wait, token, item, id); err != nil && wait.Err() == nil {
				return err
			}
		}
		if err := e.waitDeleteItem(wait, token, item, ""); err != nil && wait.Err() == nil {
			return err
		}
	}
	// A caller cancellation leaves the fixed decision available for retry.
	// An internal timeout instead records the still-active reason for the user.
	return ctx.Err()
}

func (e *Engine) waitDeleteItem(ctx context.Context, token string, item deletePreviewItem, jobID string) error {
	_, err := waitUntil(ctx, e, func() (struct{}, bool, error) {
		done := false
		err := e.store.View(ctx, func(tx Reader) error {
			row, err := get[deletePreviewRow](tx, previewBucket, token)
			if err != nil {
				return err
			}
			if _, done = row.Decided[item.ID]; done {
				return nil
			}
			if jobID != "" {
				job, err := get[jobRow](tx, "jobs", jobID)
				done = jobGeneration(job) != item.Stop.Jobs[jobID] || job.State != "Running" && job.State != "StopRequested"
				return err
			}
			if id := item.Stop.RunID; id != "" {
				run, err := get[runRow](tx, "runs", id)
				if err != nil || run.State == "CancelRequested" {
					return err
				}
			}
			for _, id := range item.Stop.Calls {
				call, err := get[callRow](tx, "tool_calls", id)
				if err != nil || call.Result.State == "Running" || call.Result.State == "Pending" || call.EffectState == "Dispatched" {
					return err
				}
			}
			done = true
			return nil
		})
		if errors.Is(err, core.ErrNotFound) {
			return struct{}{}, true, nil // Recheck disappearance in the writer.
		}
		return struct{}{}, done, err
	})
	return err
}

// Pass the checked process reference directly to the runner. Looking up the
// job again by ID inside a tool dispatch could target a replacement process.
func (e *Engine) stopDeleteJob(ctx context.Context, item deletePreviewItem, id, generation string) error {
	name := "job_stop"
	for {
		var job jobRow
		var tc core.ToolContext
		err := e.store.View(ctx, func(tx Reader) error {
			session, err := deletionSession(tx, item.ID)
			if err != nil {
				return err
			}
			incarnation, err := get[string](tx, incarnationBucket, item.ID)
			if err != nil {
				return err
			}
			if session.unverified || incarnation != item.Incarnation || session.Scope != item.Scope || session.Version != item.Version || session.Busy != "" && session.Busy != item.Stop.RunID {
				return core.ErrConflict
			}
			job, err = get[jobRow](tx, "jobs", id)
			if err != nil {
				return err
			}
			if jobGeneration(job) != generation || jobFinished(job.State) {
				return core.ErrConflict
			}
			t, mode, err := e.deleteJobOwner(tx, item.ID, job)
			if err != nil {
				return err
			}
			if job.State == "StopRequested" {
				if job.Managed {
					return nil // The existing WaitJob watcher owns the receipt.
				}
				name = "job_output"
			}
			args := map[string]any{"job_id": id, "process_ref": job.ProcessRef}
			if name == "job_stop" {
				args["reason"] = deleteStopReason
			} else {
				args["wait_ms"] = 200
			}
			def, _ := core.BuiltinTool(name)
			tc = t.toolContext(e.cfg.Root, mode, core.ToolCall{Tool: def.Ref, Args: raw(args)}, uid())
			tc.CallID = tc.ActionID
			return nil
		})
		if err != nil || tc.CallID == "" {
			return err
		}
		data, err := core.RunBuiltin(ctx, e.cfg.Runner, tc, false)
		if err != nil {
			return err
		}
		var reply jobReply
		if decode(data, &reply) != nil || !job.matches(reply) || !jobFinished(reply.State) && reply.State != "StopRequested" && reply.State != "Running" {
			return core.ErrOutcomeUnknown
		}
		err = e.update(ctx, func(tx Transaction) error {
			current, err := get[jobRow](tx, "jobs", id)
			if err != nil {
				return err
			}
			if jobGeneration(current) != generation || jobFinished(current.State) {
				return core.ErrConflict
			}
			return saveJob(tx, &current, reply)
		})
		if err != nil || job.Managed || jobFinished(reply.State) {
			return err
		}
		name = "job_output"
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
