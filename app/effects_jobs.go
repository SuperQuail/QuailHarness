package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

type jobRow struct {
	jobCheckpoint
	ID, CallID, NodeID, ProcessRef, State, OutputRef string
	ExitCode                                         *int64
	TTY, Managed, Reviewed                           bool
	OwnerID                                          string
	Remote                                           bool `json:",omitempty"`
}

func jobGeneration(job jobRow) string {
	return digest(raw([]string{job.ID, job.CallID, job.NodeID, job.ProcessRef, job.OwnerID}))
}

type jobRequest struct {
	ID         string `json:"job_id"`
	State      string
	Background bool
	TTY        bool
	WaitMS     int64 `json:"wait_ms"`
}

type jobCheckpoint struct {
	TimedOut         bool   `json:"timed_out,omitempty"`
	UntrackedService bool   `json:"untracked_service,omitempty"`
	SandboxHint      string `json:"sandbox_hint,omitempty"`
	Skipped          int    `json:"checkpoint_skipped,omitempty"`
	Disabled         bool   `json:"checkpoint_disabled,omitempty"`
	Error            string `json:"checkpoint_error,omitempty"`
}

type jobReply struct {
	jobCheckpoint
	ID        string `json:"job_id"`
	Process   string `json:"process_ref"`
	State     string
	Exit      *int64 `json:"exit_code"`
	OutputRef string `json:"output_ref"`
}

type jobWaiter interface {
	WaitJob(context.Context, string, string) (json.RawMessage, error)
}

func (e *Engine) canManageJobs(t taskRow, tty bool) bool {
	for _, name := range []string{"job_list", "job_output", "job_stop", "job_input"} {
		if name == "job_input" && !tty {
			continue
		}
		def, ok := core.BuiltinTool(name)
		if !ok || !hasRef(t.Tools, def.Ref) || e.needsLoad(def.Ref) && !hasRef(t.Loaded, def.Ref) {
			return false
		}
		if _, ok := e.defs[def.Ref]; !ok {
			return false
		}
	}
	return e.cfg.Runner != nil
}

func jobFinished(state string) bool {
	switch state {
	case "Exited", "Stopped", "Cancelled", "Failed", "Succeeded":
		return true
	}
	return false
}

// Only the originating task and subsequent root turns of its own session
// may control a job. The process reference is supplied by the host, never by the model.
func (e *Engine) mayUseJob(r Reader, t taskRow, job jobRow) (bool, error) {
	if job.NodeID != nodeFor(t) {
		return false, nil
	}
	call, err := get[callRow](r, "tool_calls", job.CallID)
	if errors.Is(err, core.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	launch, ok := core.BuiltinTool("exec_command")
	if !ok || call.Call.Tool != launch.Ref || call.Result.State != "Succeeded" || job.ProcessRef == "" || call.Workspace != t.Workspace || call.Root != t.root(e.cfg.Root) {
		return false, nil
	}
	if call.TaskID == t.ID {
		return true, nil
	}
	if t.InstanceID != "" || t.ParentID != "" || t.SessionID == "" {
		return false, nil
	}
	owner, err := get[taskRow](r, "tasks", call.TaskID)
	if errors.Is(err, core.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return owner.InstanceID == "" && owner.ParentID == "" && owner.Scope == t.Scope && owner.SessionID == t.SessionID && owner.Workspace == t.Workspace, nil
}

func (e *Engine) jobTool(ctx context.Context, t taskRow, c callRow) (json.RawMessage, error) {
	var input jobRequest
	if decode(c.Call.Args, &input) != nil || input.WaitMS < 0 || input.WaitMS > 300000 {
		return nil, core.ErrInvalid
	}
	if c.Call.Tool.Name == "job_list" {
		result := make([]map[string]any, 0)
		err := e.store.View(ctx, func(r Reader) error {
			jobs, err := rows[jobRow](r, "jobs")
			if err != nil {
				return err
			}
			for _, job := range jobs {
				if input.State != "" && job.State != input.State {
					continue
				}
				visible, err := e.mayUseJob(r, t, job)
				if err != nil {
					return err
				}
				if visible {
					result = append(result, map[string]any{"job_id": job.ID, "state": job.State, "exit_code": job.ExitCode})
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		slices.SortFunc(result, func(a, b map[string]any) int { return strings.Compare(strVal(a["job_id"]), strVal(b["job_id"])) })
		return raw(map[string]any{"jobs": result}), nil
	}
	var job jobRow
	err := e.store.View(ctx, func(r Reader) error {
		var err error
		job, err = get[jobRow](r, "jobs", input.ID)
		if errors.Is(err, core.ErrNotFound) {
			return core.ErrDenied
		}
		if err != nil {
			return err
		}
		visible, err := e.mayUseJob(r, t, job)
		if err != nil {
			return err
		}
		if !visible || job.ID != input.ID || c.Call.Tool.Name == "job_output" && c.CommandBinding.JobGeneration != "" && c.CommandBinding.JobGeneration != jobGeneration(job) {
			return core.ErrDenied
		}
		if c.Call.Tool.Name == "job_input" && (!job.TTY || job.State != "Running") {
			return core.ErrDenied
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if c.Call.Tool.Name == "job_stop" && (jobFinished(job.State) || job.State == "StopRequested") {
		return raw(map[string]any{"job_id": input.ID, "state": job.State, "exit_code": job.ExitCode}), nil
	}
	mode, err := e.effectiveMode(ctx, t)
	if err != nil {
		return nil, err
	}
	if job.State == "Unknown" || job.Managed && e.owner != nil && job.OwnerID != e.owner.ID {
		return nil, core.ErrOutcomeUnknown
	}
	if mode == core.ReadOnly && c.Call.Tool.Name == "job_stop" {
		return nil, core.ErrDenied
	}
	// A newly restricted turn cannot send commands to an unrestricted shell.
	if c.Call.Tool.Name == "job_input" {
		switch mode {
		case core.WorkspaceWrite:
			if c.CommandBinding.JobGeneration != jobGeneration(job) {
				return nil, core.ErrDenied
			}
		case core.AutoApprove:
			if !job.Reviewed || c.ReviewID == "" {
				return nil, core.ErrDenied
			}
		case core.FullAccess:
		default:
			return nil, core.ErrDenied
		}
	}
	args, err := decodeObject(c.Call.Args)
	if err != nil {
		return nil, err
	}
	args["process_ref"] = job.ProcessRef
	call := c.Call
	call.Args = raw(args)
	tc := t.toolContext(e.cfg.Root, mode, call, c.Result.ActionID)
	tc.CallID = c.Result.CallID
	ctx, cancel := context.WithTimeout(ctx, time.Duration(max(30000, input.WaitMS+1000))*time.Millisecond)
	defer cancel()
	var data json.RawMessage
	if call.Tool.Name == "job_input" {
		data, err = e.runCommand(ctx, c, tc, false)
	} else {
		data, err = core.RunBuiltin(ctx, e.cfg.Runner, tc, false)
	}
	if err != nil {
		return nil, err
	}
	var reply jobReply
	if decode(data, &reply) != nil || !job.matches(reply) {
		if call.Tool.Name == "job_stop" || call.Tool.Name == "job_input" {
			return nil, errUnknown
		}
		return nil, core.ErrConflict
	}
	return data, nil
}

// Save the generation together with the launch result. A reused job ID can
// never replace another job's owner or bind an old stop to a new process.
func (e *Engine) recordJobResult(tx Transaction, c *callRow) error {
	name := c.Call.Tool.Name
	if name != "exec_command" && name != "job_output" && name != "job_stop" && name != "job_input" {
		return nil
	}
	var input jobRequest
	var reply jobReply
	if decode(c.Call.Args, &input) != nil {
		return core.ErrInvalid
	}
	// A runner error may quote its private arguments, even when there is
	// no JSON receipt. Keep review failures and their explanations intact.
	if f := c.Result.Failure; f != nil && f.Code != ReviewFailedCode && f.Code != ReviewDeniedCode {
		c.Result.Failure = &core.Failure{Code: f.Code, Reason: f.Code}
		if _, known := toolReasons[f.ReasonCode]; known {
			c.Result.Failure.ReasonCode = f.ReasonCode
		}
		if c.Result.State == "Unknown" {
			c.Result.Failure.Reason = errUnknown.Error()
		}
	}
	if len(c.Result.Data) == 0 && c.Result.State != "Succeeded" {
		return nil
	}
	var value any
	d := json.NewDecoder(bytes.NewReader(c.Result.Data))
	d.UseNumber()
	if err := d.Decode(&value); err != nil {
		return core.ErrInvalid
	}
	stripProcessRefs(value)
	original := c.Result.Data
	c.Result.Data = raw(value)
	if c.Result.State != "Succeeded" {
		return nil
	}
	data, object := value.(map[string]any)
	if name == "exec_command" && !input.Background && !input.TTY && !object {
		return nil
	}
	if !object || decode(original, &reply) != nil {
		return core.ErrInvalid
	}
	// Cancellation can win before promotion. A confirmed terminal receipt
	// without a job ID still carries the real exit status and output.
	if name == "exec_command" && reply.ID == "" && (jobFinished(reply.State) || reply.State == "" && !input.Background && !input.TTY) {
		return nil
	}
	if reply.State != "" && !jobFinished(reply.State) && reply.State != "Running" && reply.State != "StopRequested" && reply.State != "Unknown" {
		return core.ErrInvalid
	}
	if name == "exec_command" {
		if c.WorkspaceEscalation {
			return core.ErrDenied
		}
		if strings.TrimSpace(reply.ID) == "" || len(reply.ID) > 255 {
			return core.ErrInvalid
		}
		t, err := get[taskRow](tx, "tasks", c.TaskID)
		if err != nil {
			return err
		}
		if !e.canManageJobs(t, input.TTY) {
			return core.ErrDenied
		}
		_, managed := e.cfg.Runner.(jobWaiter)
		if reply.Process == "" && !managed {
			reply.Process = reply.ID
		}
		if strings.TrimSpace(reply.Process) == "" {
			return core.ErrInvalid
		}
		if reply.State == "" {
			reply.State = "Running"
		}
		data["state"] = reply.State
		c.Result.Data = raw(data)
		prior, err := get[jobRow](tx, "jobs", reply.ID)
		if err == nil {
			if prior.CallID != c.Result.CallID || prior.ProcessRef != reply.Process {
				return core.ErrConflict
			}
			return nil
		}
		if !errors.Is(err, core.ErrNotFound) {
			return err
		}
		job := jobRow{
			ID: reply.ID, CallID: c.Result.CallID, NodeID: nodeFor(t), ProcessRef: reply.Process,
			TTY: input.TTY, Managed: managed, Reviewed: c.ReviewID != "", Remote: e.remote.Generation != "",
		}
		if managed && e.owner != nil {
			job.OwnerID = e.owner.ID
		}
		return saveJob(tx, &job, reply)
	}
	job, err := get[jobRow](tx, "jobs", input.ID)
	if err != nil {
		return err
	}
	if !job.matches(reply) {
		return core.ErrConflict
	}
	if name == "job_stop" && (reply.State == "" || job.Remote) {
		reply.State = "StopRequested"
	}
	if name == "job_output" && job.OutputRef == "" {
		job.OutputRef = "tool_results/" + c.Result.CallID
	}
	if err := saveJob(tx, &job, reply); err != nil {
		return err
	}
	data["state"], data["job_id"] = job.State, job.ID
	if job.ExitCode != nil {
		data["exit_code"] = job.ExitCode
	}
	c.Result.Data = raw(data)
	return nil
}

func decodeObject(data []byte) (map[string]any, error) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&m); err != nil || m == nil {
		return nil, fmt.Errorf("%w: expected JSON object", core.ErrInvalid)
	}
	return m, nil
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
