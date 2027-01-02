package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

// RemoteTerminalRequest never accepts a process reference or an arbitrary shell.
type RemoteTerminalRequest struct{ WorkspaceID, Action, Key, JobID, Text string }
type RemoteTerminalResult struct {
	JobID, State, Output string
	SkippedBytes         int64
	Truncated            bool
}
type terminalReply struct {
	jobReply
	Output       string
	Cursor       int64
	SkippedBytes int64 `json:"skipped_bytes"`
	Truncated    bool
}

func (reply terminalReply) public() RemoteTerminalResult {
	return RemoteTerminalResult{reply.ID, reply.State, reply.Output, reply.SkippedBytes, reply.Truncated}
}
func (e *Engine) RemoteTerminal(ctx context.Context, q RemoteTerminalRequest) (RemoteTerminalResult, error) {
	var zero RemoteTerminalResult
	if q.WorkspaceID == "" || e.remote.WorkspaceID != "" && q.WorkspaceID != e.remote.WorkspaceID || e.cfg.Mode == core.ReadOnly {
		return zero, core.ErrDenied
	}
	if q.Action != "output" && q.Key == "" {
		return zero, core.ErrInvalid
	}
	var job remoteAction
	scope := "terminal/" + q.WorkspaceID
	if q.Action != "start" {
		id, err := read[string](ctx, e, remoteJobs, q.JobID)
		if err != nil {
			return zero, core.ErrDenied
		}
		job, err = read[remoteAction](ctx, e, remoteActions, id)
		if err != nil {
			return zero, err
		}
		if job.Agent || job.Scope != scope || job.JobID != q.JobID || job.Target != e.remote || !job.job() {
			return zero, core.ErrDenied
		}
	}
	return e.terminalAction(ctx, scope, q, job)
}

func (e *Engine) terminalAction(ctx context.Context, scope string, q RemoteTerminalRequest, job remoteAction) (RemoteTerminalResult, error) {
	var zero RemoteTerminalResult
	r, err := e.remoteRunner()
	if err != nil {
		return zero, err
	}
	if _, ok := r.(jobWaiter); !ok {
		return zero, core.ErrUnsupported
	}
	name := "job_" + q.Action
	args := map[string]any{"job_id": q.JobID, "process_ref": job.ProcessRef}
	switch q.Action {
	case "start":
		if q.JobID != "" || strings.TrimSpace(q.Text) == "" {
			return zero, core.ErrInvalid
		}
		name = "exec_command"
		args = map[string]any{"command": q.Text, "shell": "sh", "tty": true, "timeout_ms": 300000}
	case "input":
		if q.Text == "" {
			return zero, core.ErrInvalid
		}
		args["chars"] = q.Text
	case "output":
		args["cursor"] = job.Cursor
		args["wait_ms"] = 250
	case "stop":
		args["reason"] = "User requested stop"
	default:
		return zero, core.ErrInvalid
	}
	id := digest([]byte(scope + "/" + q.Key))
	if q.Action == "output" {
		id = uid()
	}
	def, _ := core.BuiltinTool(name)
	tc := core.ToolContext{Root: e.cfg.Root, Scope: scope, Mode: core.WorkspaceWrite, ActionID: id, CallID: id, AllowBackground: true, Call: core.ToolCall{Tool: def.Ref, Args: raw(args)}}
	if q.Action == "output" {
		return e.terminalOutput(ctx, r, tc, job)
	}
	a := remoteAction{RemoteOperation: RemoteOperation{ID: id, Kind: q.Action, State: "Dispatched", JobID: q.JobID}, Target: e.remote, Scope: scope, CallID: id, LaunchID: job.ID, Digest: digest(raw(tc.Call))}
	if prior, er := read[remoteAction](ctx, e, remoteActions, id); er == nil {
		if prior.Target != a.Target || prior.Digest != a.Digest || prior.Scope != scope || prior.LaunchID != a.LaunchID {
			return zero, core.ErrConflict
		}
		if prior.State == "Dispatched" || prior.State == "Unknown" {
			return zero, core.ErrOutcomeUnknown
		}
		if prior.State == "Denied" || prior.State == "Failed" {
			return zero, core.ErrDenied
		}
		if prior.Kind == "input" && prior.State == "Succeeded" {
			prior.State = job.State
		}
		return RemoteTerminalResult{JobID: prior.JobID, State: prior.State}, nil
	} else if !errors.Is(er, core.ErrNotFound) {
		return zero, er
	}
	if q.Action == "input" || q.Action == "start" {
		if q.Action == "input" && job.State != "Running" {
			return zero, core.ErrDenied
		}
		checked, ok := r.(core.WorkspaceCommandRunner)
		if !ok {
			return zero, core.ErrDenied
		}
		decision, er := checked.CheckWorkspaceCommand(ctx, tc)
		if er != nil || decision.Verdict != "allow" {
			return zero, core.ErrDenied
		}
	}
	if _, err = e.remoteRunner(); err != nil {
		return zero, err
	}
	err = e.update(ctx, func(tx Transaction) error {
		if job.ID != "" {
			cur, er := get[remoteAction](tx, remoteActions, job.ID)
			if er != nil {
				return er
			}
			if cur.Target != a.Target || cur.ProcessRef != job.ProcessRef || cur.JobID != q.JobID || !cur.open() || cur.StopID != "" || q.Action == "input" && cur.State != "Running" {
				return core.ErrDenied
			}
			if q.Action == "stop" {
				cur.StopID = a.ID
				if er = saveRemote(tx, cur); er != nil {
					return er
				}
			}
		}
		return e.admitRemote(tx, a)
	})
	if err != nil {
		return zero, err
	}
	data, runErr := r.Run(ctx, tc)
	result := a.result(data, runErr)
	reply, err := e.finishTerminal(ctx, a, result, "executor")
	if err != nil {
		return zero, core.ErrOutcomeUnknown
	}
	if runErr != nil {
		return zero, core.ErrDenied
	}
	if q.Action == "stop" {
		reply.State = "StopRequested"
	}
	return reply.public(), nil
}

// Persist only process ownership and a cursor. A stop acknowledgment never
// serves as proof of exit, including when the peer already reports Stopped.
func (e *Engine) finishTerminal(ctx context.Context, a remoteAction, result core.ToolResult, source string) (terminalReply, error) {
	var reply terminalReply
	state := result.State
	if state == "Succeeded" {
		if len(result.Data) > core.MaxToolBytes || decode(result.Data, &reply) != nil || a.Kind == "start" && (strings.TrimSpace(reply.ID) == "" || len(reply.ID) > 255 || strings.TrimSpace(reply.Process) == "") || a.Kind != "start" && reply.ID != "" && reply.ID != a.JobID {
			state = "Unknown"
		}
	}
	err := e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		cur, err := get[remoteAction](tx, remoteActions, a.ID)
		if err != nil {
			return err
		}
		if cur.Target != a.Target || cur.Digest != a.Digest || cur.CallID != a.CallID || cur.LaunchID != a.LaunchID {
			return core.ErrConflict
		}
		if !cur.open() || cur.job() {
			return nil
		}
		if cur.Kind == "start" && state == "Succeeded" {
			if _, er := tx.Get(remoteJobs, reply.ID); er == nil {
				return core.ErrConflict
			} else if !errors.Is(er, core.ErrNotFound) {
				return er
			}
			if err = put(tx, remoteJobs, reply.ID, cur.ID); err != nil {
				return err
			}
			cur.JobID, cur.ProcessRef, cur.Cursor = reply.ID, reply.Process, reply.Cursor
			state = "Running"
			if reply.State != "Running" {
				state = "Unknown"
			}
		} else if cur.LaunchID != "" {
			job, er := get[remoteAction](tx, remoteActions, cur.LaunchID)
			if er != nil {
				return er
			}
			if job.Target != cur.Target || job.JobID != cur.JobID || reply.Process != "" && reply.Process != job.ProcessRef {
				return core.ErrConflict
			}
			if cur.Kind == "stop" && !job.open() && state == "Succeeded" {
				state, cur.ExitCode = job.State, job.ExitCode
			}
			if cur.Kind == "stop" && job.open() {
				switch state {
				case "Succeeded":
					state, job.State = "StopRequested", "StopRequested"
				case "Unknown":
					job.State = "Unknown"
				default:
					job.StopID = ""
				}
				if er = saveRemote(tx, job); er != nil {
					return er
				}
			}
		}
		if state == "Unknown" && cur.State == state {
			return nil
		}
		cur.observe(source, state)
		return saveRemote(tx, cur)
	})
	if err == nil && state == "Unknown" {
		err = core.ErrOutcomeUnknown
	}
	return reply, err
}

func (e *Engine) terminalOutput(ctx context.Context, r remoteRunner, tc core.ToolContext, job remoteAction) (RemoteTerminalResult, error) {
	var zero RemoteTerminalResult
	if job.Target != e.remote {
		return zero, core.ErrOutcomeUnknown
	}
	data, err := r.Run(ctx, tc)
	var reply terminalReply
	if err != nil || len(data) > core.MaxToolBytes || decode(data, &reply) != nil || reply.ID != job.JobID || reply.Process != "" && reply.Process != job.ProcessRef || reply.Cursor < job.Cursor {
		return zero, core.ErrOutcomeUnknown
	}
	if jobFinished(reply.State) {
		if err = e.waitRemoteJob(ctx, job); err != nil {
			return zero, err
		}
	} else if reply.State != "Running" && reply.State != "StopRequested" {
		return zero, core.ErrOutcomeUnknown
	}
	err = e.update(ctx, func(tx Transaction) error {
		cur, err := get[remoteAction](tx, remoteActions, job.ID)
		if err != nil {
			return err
		}
		if cur.Cursor != job.Cursor || cur.ProcessRef != job.ProcessRef || cur.Target != job.Target {
			return core.ErrConflict
		}
		cur.Cursor = reply.Cursor
		reply.State = cur.State
		if cur.Cursor == job.Cursor {
			return nil
		}
		return saveRemote(tx, cur)
	})
	return reply.public(), err
}

// StopRemote is the final dispatch barrier before closing this engine. A
// different runner generation can only look up the previous exit receipt.
func (e *Engine) StopRemote(ctx context.Context) error {
	if e.remote == (remoteTarget{}) {
		return nil
	}
	e.remoteStopping.Store(true)
	if _, err := e.remoteRunner(); err != nil {
		return err
	}
	return e.verifyRemoteJobs(ctx, true)
}
func (e *Engine) verifyRemoteJobs(ctx context.Context, stop bool) error {
	active, err := list[remoteAction](ctx, e, remoteActive)
	if err != nil {
		return errors.Join(core.ErrOutcomeUnknown, err)
	}
	if stop {
		for _, a := range active {
			if !a.job() || a.StopID != "" || a.State == "StopRequested" || a.Target != e.remote {
				continue
			}
			_, _ = e.terminalAction(ctx, a.Scope, RemoteTerminalRequest{Action: "stop", JobID: a.JobID, Key: "shutdown/" + a.ID}, a)
		}
	}
	for _, a := range active {
		if !a.job() {
			continue
		}
		if !a.Target.sameWorkspace(e.remote) {
			return core.ErrConflict
		}
		waitCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		err = e.waitRemoteJob(waitCtx, a)
		cancel()
		if err != nil && !errors.Is(err, core.ErrOutcomeUnknown) {
			return err
		}
	}
	remaining, err := list[remoteAction](ctx, e, remoteActive)
	if err != nil || len(remaining) != 0 {
		return errors.Join(core.ErrOutcomeUnknown, err)
	}
	return nil
}
func (e *Engine) waitRemoteJob(ctx context.Context, job remoteAction) error {
	waiter, ok := e.cfg.Runner.(jobWaiter)
	if !ok {
		return core.ErrOutcomeUnknown
	}
	data, err := waiter.WaitJob(ctx, job.JobID, job.ProcessRef)
	var reply jobReply
	if err != nil || len(data) > core.MaxToolBytes || json.Unmarshal(data, &reply) != nil || reply.ID != job.JobID || reply.Process != "" && reply.Process != job.ProcessRef || !jobFinished(reply.State) {
		reply = jobReply{State: "Unknown"}
	}
	err = e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		cur, er := get[remoteAction](tx, remoteActions, job.ID)
		if er != nil {
			return er
		}
		if cur.Target != job.Target || cur.JobID != job.JobID || cur.ProcessRef != job.ProcessRef {
			return core.ErrConflict
		}
		if !cur.open() {
			return nil
		}
		if cur.Agent {
			j, er := get[jobRow](tx, "jobs", cur.JobID)
			if er != nil {
				return er
			}
			if j.ProcessRef != cur.ProcessRef || j.CallID != cur.CallID {
				return core.ErrConflict
			}
			return saveJob(tx, &j, reply)
		}
		return settleRemoteExit(tx, cur, reply)
	})
	if err != nil || reply.State == "Unknown" {
		return errors.Join(core.ErrOutcomeUnknown, err)
	}
	return nil
}
func settleRemoteExit(tx Transaction, cur remoteAction, reply jobReply) error {
	if !cur.open() || cur.State == reply.State {
		return nil
	}
	cur.ExitCode = reply.Exit
	cur.observe("wait", reply.State)
	if cur.StopID != "" && jobFinished(reply.State) {
		stop, err := get[remoteAction](tx, remoteActions, cur.StopID)
		if err != nil {
			return err
		}
		if stop.State == "StopRequested" {
			stop.observe("wait", reply.State)
			stop.ExitCode = reply.Exit
			if err = saveRemote(tx, stop); err != nil {
				return err
			}
		}
	}
	return saveRemote(tx, cur)
}
