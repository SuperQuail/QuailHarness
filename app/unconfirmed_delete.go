package app

import (
	"context"
	"errors"
	"slices"

	"github.com/superquail/quailharness/core"
)

// Probe OS locks outside Store transactions. Owner IDs are never reused, so
// only a positive observation of departure carries over to the next snapshot.
func (e *Engine) departedDeleteOwners(ctx context.Context) (map[string]bool, error) {
	if _, remote := e.cfg.Runner.(fixedRunner); e.owner == nil || remote {
		return nil, nil
	}
	ids := map[string]bool{}
	err := e.store.View(ctx, func(tx Reader) error {
		if err := visitRows(tx, "run_owners", func(_ string, id string) error {
			ids[id] = true
			return nil
		}); err != nil {
			return err
		}
		return visitRows(tx, "jobs", func(_ string, job jobRow) error {
			if job.State == "Unknown" && job.Managed && job.NodeID == localNodeID {
				ids[job.OwnerID] = true
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	gone := map[string]bool{e.owner.ID: false}
	for id := range ids {
		if id == "" || id == e.owner.ID {
			continue
		}
		if alive, err := e.owner.Alive(id); err == nil {
			gone[id] = !alive
		}
	}
	return gone, nil
}

// Children retains instance IDs after completion. Verify the result and task
// written by finishChild, including that it removed the execution frame.
func (w *deleteWork) checkFinishedChildren(tx Reader, parent taskRow, seen map[string]bool) error {
	for _, id := range parent.Children {
		if id == "" || seen[id] {
			return core.ErrConflict
		}
		seen[id] = true
		c, err := get[childRow](tx, "instances", id)
		if err != nil {
			return err
		}
		if c.ID != id || c.ParentID != parent.ID || c.RunID != parent.RunID || c.TaskID == "" ||
			c.Workspace != (core.WorkspaceRef{}) || c.validateResult() != nil {
			return core.ErrConflict
		}
		t, err := get[taskRow](tx, "tasks", c.TaskID)
		if err != nil {
			return err
		}
		if t.ID != c.TaskID || t.InstanceID != id || t.ParentID != parent.ID || t.RunID != parent.RunID ||
			t.SessionID != parent.SessionID || t.Scope != parent.Scope || t.Role == "" || t.State != c.State ||
			t.Workspace != (core.WorkspaceRef{}) || t.WorkspacePath != "" {
			return core.ErrConflict
		}
		if _, err := tx.Get("frames", t.ID); err == nil {
			return core.ErrConflict
		} else if !errors.Is(err, core.ErrNotFound) {
			return err
		}
		w.control("finished-child", id, t.State, t.Version, c.FinishedSeq)
		if err := w.checkFinishedChildren(tx, t, seen); err != nil {
			return err
		}
	}
	return nil
}

// A departed local owner cannot acknowledge cancellation. Only discard a
// stopped, fully identified main task, never reclaim or execute its frame.
// Incompatible frozen tools can make this session history-only on reopen.
func stoppedDelete(tx Reader, s deletionHeader, w *deleteWork, owner string) (string, error) {
	r := w.run
	t := w.tasks[r.TaskID]
	if r.State != "CancelRequested" || r.WaitReason != "" || s.InternalHistory == nil || !*s.InternalHistory || r.SessionID != s.ID || r.ID != s.Busy {
		return "", nil
	}
	if r.ApprovalID != "" || r.QuestionID != "" || w.reasons["pending-approval"] || w.reasons["active-child"] ||
		len(w.calls) != 0 || len(w.jobs) != 0 || len(w.tasks) != 1 {
		return "", nil
	}
	if t.Role != "main" || t.SummaryOnly || t.ParentID != "" || t.InstanceID != "" ||
		t.State != "Running" || t.WaitReason != "" ||
		t.Workspace != (core.WorkspaceRef{}) || t.WorkspacePath != "" {
		return "", nil
	}
	if err := w.checkFinishedChildren(tx, t, map[string]bool{}); err != nil {
		if errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrConflict) {
			return "", nil
		}
		return "", err
	}
	data, err := tx.Get("frames", t.ID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return "", err
	}
	if err == nil {
		var f executionFrame
		// A model request lost with its owner can only be discarded. A
		// partial dispatch marker cannot establish what was in progress.
		if decode(data, &f) != nil || f.InFlight != (f.Dispatch != nil) ||
			f.InFlight && (f.TurnID == "" || f.Dispatch.SentAt.IsZero() || f.Pending != nil || f.Final != nil) {
			return "", nil
		}
	}
	return digest(raw([]any{"stopped", w.revision(owner), r.Cursor, t.ID, digest(data)})), nil
}

// Plan both permissions independently. Withhold the stop as well if any old
// outcome cannot be discarded. No confirmation can then stop only half of an
// item or discard a live task without waiting for the cancellation receipt.
func (e *Engine) planDeletes(tx Reader, sessions map[string]deletionHeader, work map[string]*deleteWork, departed map[string]bool) error {
	seen := map[string][]string{}
	stops := map[string]*deleteStop{}
	for sid, w := range work {
		s := sessions[sid]
		var err error
		// A child or job may still be running while the root awaits input.
		w.running = w.running || w.reasons["running"] || len(w.children) != 0
		if len(w.reasons) == 0 || w.invalid || s.Busy != w.run.ID {
			continue
		}
		var owner string
		if e.owner != nil && w.run.ID != "" {
			owner, err = get[string](tx, "run_owners", w.run.ID)
			if errors.Is(err, core.ErrNotFound) || err == nil && owner == "" {
				continue
			}
			if err != nil {
				return err
			}
			if gone, known := departed[owner]; departed != nil && !known {
				continue
			} else if gone {
				key, err := stoppedDelete(tx, s, w, owner)
				if err != nil {
					return err
				}
				if key != "" {
					seen[sid] = []string{key}
				}
				continue
			}
		}
		if e.blockedSessions[sid] {
			continue
		}
		var stop *deleteStop
		if w.run.ID != "" || len(w.jobs) > 0 {
			stop, err = e.previewStop(tx, s, w, owner)
			if err != nil {
				return err
			}
			if stop == nil {
				continue
			}
		}
		if !w.reasons["unknown-outcome"] && !w.unknownJob {
			w.stop = stop
		} else if departed != nil {
			stops[sid] = stop
			seen[sid] = nil
		}
	}
	if len(seen) == 0 {
		return nil
	}

	// The one current run was validated above. Every other run, task, call
	// and job must pass the same history checks before and after stopping.
	runSessions := map[string]string{}
	if err := visitDeleteRuns(tx, func(id string, r runRow, bad bool) error {
		sid := r.SessionID
		if bad {
			delete(seen, sid)
			return nil
		}
		if _, check := seen[sid]; !check {
			return nil
		}
		runSessions[id] = sid
		if work[sid].run.ID == id {
			return nil
		}
		if r.ID != id || !terminal(r.State) || r.ApprovalID != "" || r.QuestionID != "" || r.WaitReason != "" {
			delete(seen, sid)
			return nil
		}
		if r.State != "Unknown" {
			return nil
		}
		if _, err := tx.Get("run_owners", id); !errors.Is(err, core.ErrNotFound) {
			delete(seen, sid)
			return nil
		}
		t, err := get[taskRow](tx, "tasks", r.TaskID)
		if err != nil || t.ID != r.TaskID || t.SessionID != sid || t.RunID != id || t.State != "Unknown" ||
			t.Role != "main" || t.ParentID != "" || t.InstanceID != "" || t.Workspace != (core.WorkspaceRef{}) {
			delete(seen, sid)
			return nil
		}
		if _, err := tx.Get("frames", r.TaskID); !errors.Is(err, core.ErrNotFound) {
			delete(seen, sid)
			return nil
		}
		seen[sid] = append(seen[sid], digest(raw([]any{"run", id, r.Version, r.Cursor, t.ID, t.Version})))
		return nil
	}); err != nil {
		return err
	}
	taskRuns := map[string]string{}
	if err := visitRows(tx, "tasks", func(id string, t taskRow) error {
		sid := t.SessionID
		if sid == "" {
			sid = runSessions[t.RunID]
		}
		taskRuns[id] = t.RunID
		if _, ok := seen[sid]; !ok {
			return nil
		}
		if t.ID != id || runSessions[t.RunID] != sid || t.Role != "" && (t.Workspace != (core.WorkspaceRef{}) || !terminal(t.State) && t.RunID != work[sid].run.ID) {
			delete(seen, sid)
		}
		return nil
	}); err != nil {
		return err
	}
	calls := map[string]string{}
	launches := map[string]bool{}
	if err := visitRows(tx, "tool_calls", func(id string, c callRow) error {
		sid := runSessions[c.RunID]
		if sid == "" {
			sid = runSessions[taskRuns[c.TaskID]]
		}
		if _, ok := seen[sid]; !ok {
			return nil
		}
		// Only the current stop can wait for an outstanding receipt. A
		// departed owner cannot settle an incomplete or unrecognized call.
		switch c.Result.State {
		case "Pending", "Running":
			if stops[sid] == nil || c.RunID != stops[sid].RunID {
				delete(seen, sid)
				return nil
			}
		case "Succeeded", "Failed", "Denied", "Cancelled", "Unknown":
			if c.EffectState == "Dispatched" {
				delete(seen, sid)
				return nil
			}
		default:
			delete(seen, sid)
			return nil
		}
		if c.Workspace != (core.WorkspaceRef{}) || c.Result.CallID != id || runSessions[c.RunID] != sid || taskRuns[c.TaskID] != c.RunID {
			delete(seen, sid)
			return nil
		}
		calls[id] = sid
		launches[id] = c.Call.Tool.Name == "exec_command" && c.Result.State == "Succeeded"
		if c.Result.State == "Unknown" {
			seen[sid] = append(seen[sid], digest(raw([]any{"call", id, c.Result.ActionID, c.EffectState})))
		}
		return nil
	}); err != nil {
		return err
	}
	checkedJobs := map[string]bool{}
	if err := visitRows(tx, "jobs", func(id string, j jobRow) error {
		if jobFinished(j.State) {
			return nil
		}
		sid := calls[j.CallID]
		if _, ok := seen[sid]; !ok {
			return nil
		}
		if stop := stops[sid]; stop != nil && stop.Jobs[id] == jobGeneration(j) {
			return nil
		}
		if !launches[j.CallID] || j.State != "Unknown" || !j.Managed || j.NodeID != localNodeID ||
			j.ID != id || j.ProcessRef == "" || !departed[j.OwnerID] {
			delete(seen, sid)
			return nil
		}
		checkedJobs[sid] = true
		seen[sid] = append(seen[sid], digest(raw([]any{"job", id, jobGeneration(j)})))
		return nil
	}); err != nil {
		return err
	}
	for sid, keys := range seen {
		w := work[sid]
		if len(keys) == 0 || w.unknownJob && !checkedJobs[sid] {
			continue
		}
		slices.Sort(keys)
		w.stop = stops[sid]
		w.unconfirmed = digest(raw([]any{w.snapshot(), keys}))
	}
	return nil
}
