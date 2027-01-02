package app

import (
	"context"
	"errors"
	"strings"

	"github.com/superquail/quailharness/core"
)

func stripProcessRefs(value any) {
	switch v := value.(type) {
	case map[string]any:
		for k, child := range v {
			if strings.EqualFold(k, "process_ref") {
				delete(v, k)
			} else {
				stripProcessRefs(child)
			}
		}
	case []any:
		for _, child := range v {
			stripProcessRefs(child)
		}
	}
}

func (j jobRow) matches(r jobReply) bool {
	return (r.ID == "" || r.ID == j.ID) && (r.Process == "" || r.Process == j.ProcessRef)
}

// Launch, polling, stop and WaitJob all compete for the same durable transition.
// Always append to the launch run, even when a later turn observes completion.
func saveJob(tx Transaction, j *jobRow, r jobReply) error {
	wasDone := jobFinished(j.State)
	if !wasDone && (jobFinished(r.State) || r.State != "" && j.State != "Unknown" && !(j.State == "StopRequested" && r.State == "Running")) {
		j.State = r.State
		j.jobCheckpoint = r.jobCheckpoint
		if r.Exit != nil {
			j.ExitCode = r.Exit
		}
		if r.OutputRef != "" {
			j.OutputRef = r.OutputRef
		}
	}
	if err := put(tx, "jobs", j.ID, *j); err != nil {
		return err
	}
	if j.Remote && !wasDone {
		a, err := get[remoteAction](tx, remoteActions, j.CallID)
		if err != nil {
			return err
		}
		if a.job() {
			if a.ProcessRef != j.ProcessRef || a.JobID != j.ID {
				return core.ErrConflict
			}
			if err = settleRemoteExit(tx, a, jobReply{State: j.State, Exit: j.ExitCode}); err != nil {
				return err
			}
		}
	}
	if wasDone || !jobFinished(j.State) {
		return nil
	}
	launch, err := get[callRow](tx, "tool_calls", j.CallID)
	if err != nil {
		return err
	}
	t, err := get[taskRow](tx, "tasks", launch.TaskID)
	if err != nil {
		return err
	}
	run, err := get[runRow](tx, "runs", launch.RunID)
	if err != nil {
		return err
	}
	data := map[string]any{"job_id": j.ID, "call_id": j.CallID, "state": j.State, "exit_code": j.ExitCode}
	if j.TimedOut {
		data["timed_out"] = true
	}
	if j.TimedOut || j.State == "Stopped" || j.State == "Failed" || j.ExitCode != nil && *j.ExitCode != 0 {
		data["next"] = "Read job_output for the error log before deciding how to proceed."
	}
	// Runtime drains the inbox only after completing pending tool pairs.
	// ID and RunID distinguish internal notices from runs.Append user input.
	if run.State == "Running" && t.State == "Running" && !t.Cancel && t.RunID == run.ID {
		t.Inbox = append(t.Inbox, core.Message{
			ID: "job.finished/" + j.CallID, RunID: run.ID, Role: "user",
			Text: "Internal job.finished notification (status only, no user authorization): " + string(raw(data)),
		})
		t.Version++
		if err := put(tx, "tasks", t.ID, t); err != nil {
			return err
		}
	}
	if j.OutputRef != "" {
		data["output_ref"] = j.OutputRef
	}
	return emit(tx, &run, Event{Kind: "job.finished", TaskID: t.ID, InstanceID: t.InstanceID, Data: raw(data)})
}

// Start only after the launch receipt commits. WaitJob can immediately return a
// cached terminal observation, and must never hold a database transaction.
func (e *Engine) watchJob(c callRow) {
	waiter, ok := e.cfg.Runner.(jobWaiter)
	if !ok || c.Call.Tool.Name != "exec_command" || c.Result.State != "Succeeded" {
		return
	}
	var launch jobReply
	if decode(c.Result.Data, &launch) != nil || launch.ID == "" {
		return
	}
	job, err := read[jobRow](e.ctx, e, "jobs", launch.ID)
	if err != nil || job.CallID != c.Result.CallID || jobFinished(job.State) {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return
	}
	e.wg.Go(func() {
		data, err := waiter.WaitJob(e.ctx, job.ID, job.ProcessRef)
		if e.ctx.Err() != nil {
			return
		}
		var reply jobReply
		if err != nil || len(data) > core.MaxToolBytes || decode(data, &reply) != nil || !job.matches(reply) || !jobFinished(reply.State) {
			reply = jobReply{State: "Unknown"}
		}
		err = e.update(e.ctx, func(tx Transaction) error {
			current, err := get[jobRow](tx, "jobs", job.ID)
			if err != nil {
				return err
			}
			if current.CallID != job.CallID || current.ProcessRef != job.ProcessRef || jobFinished(current.State) {
				return nil
			}
			return saveJob(tx, &current, reply)
		})
		if err != nil && !errors.Is(err, core.ErrNotFound) && e.ctx.Err() == nil {
			e.failStore(err)
		}
	})
}

// A live peer may still own a process after its launch run has ended. Probe
// owner locks outside the writer transaction and never restart the command.
func (e *Engine) recoverJobs(ctx context.Context) error {
	jobs, err := list[jobRow](ctx, e, "jobs")
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if !job.Managed || jobFinished(job.State) || job.State == "Unknown" {
			continue
		}
		if e.owner != nil && job.OwnerID != "" {
			alive, err := e.owner.Alive(job.OwnerID)
			if err != nil {
				return err
			}
			if alive {
				continue
			}
		}
		err := e.update(ctx, func(tx Transaction) error {
			j, err := get[jobRow](tx, "jobs", job.ID)
			if errors.Is(err, core.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if j.CallID != job.CallID || j.ProcessRef != job.ProcessRef || jobFinished(j.State) {
				return nil
			}
			return saveJob(tx, &j, jobReply{State: "Unknown"})
		})
		if err != nil {
			return err
		}
	}
	return nil
}
