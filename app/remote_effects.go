package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/superquail/quailharness/core"
)

// The database belongs to one registered workspace. A generation change permits
// reading a historical receipt, never operating the original process.
type remoteTarget struct {
	WorkspaceID, Root, Identity, Repository, Generation string
	Version                                             int64
}

type remoteRunner interface {
	core.Runner
	Root() string
	Identity() string
	RepositoryID() string
	Generation() string
	Reconciler
}

func remoteBinding(cfg Config) remoteTarget {
	r, ok := cfg.Runner.(remoteRunner)
	if !ok {
		return remoteTarget{WorkspaceID: cfg.RemoteWorkspaceID}
	}
	return remoteTarget{cfg.RemoteWorkspaceID, r.Root(), r.Identity(), r.RepositoryID(), r.Generation(), cfg.RemoteWorkspaceVersion}
}

func (t remoteTarget) sameWorkspace(other remoteTarget) bool {
	t.Generation = other.Generation
	return t == other
}
func (e *Engine) remoteRunner() (remoteRunner, error) {
	r, ok := e.cfg.Runner.(remoteRunner)
	if !ok || e.remote.Generation == "" || e.remote.Identity == "" {
		return nil, core.ErrUnsupported
	}
	if e.remote.Root != e.cfg.Root || remoteBinding(e.cfg) != e.remote {
		return nil, core.ErrConflict
	}
	return r, nil
}

// RemoteOperation is the entire public projection. No parameters, command
// output, raw errors, process references or target credentials are included.
type RemoteOperation struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	JobID    string `json:"jobID,omitempty"`
	ExitCode *int64 `json:"exitCode,omitempty"`
}

type remoteAction struct {
	RemoteOperation
	Target                       remoteTarget
	Digest, CallID, Scope        string
	Agent                        bool
	RollbackKey, After           string
	ProcessRef, LaunchID, StopID string
	Cursor                       int64
	Updated                      time.Time
	Receipts                     []effectReceipt
}

const (
	remoteActions = "remote_actions"
	remoteActive  = "remote_active"
	remoteRecent  = "remote_recent"
	remoteJobs    = "remote_jobs"
)

func (a remoteAction) open() bool {
	switch a.State {
	case "Dispatched", "Unknown", "Running", "StopRequested":
		return true
	}
	return false
}
func (a remoteAction) job() bool { return a.ProcessRef != "" && a.JobID != "" }
func (a *remoteAction) observe(source, state string) {
	a.State = state
	a.Receipts = append(a.Receipts, effectReceipt{Source: source, Outcome: state, ReceivedAt: now()})
}

// Only the open index participates in admission. Completed input receipts are
// still keyed by their original ID for deduplication, never scanned at startup.
func saveRemote(tx Transaction, a remoteAction) error {
	a.Updated = now()
	if err := put(tx, remoteActions, a.ID, a); err != nil {
		return err
	}
	if a.open() {
		return put(tx, remoteActive, a.ID, a)
	}
	if err := tx.Delete(remoteActive, a.ID); err != nil {
		return err
	}
	return put(tx, remoteRecent, a.Kind, a.RemoteOperation)
}
func (e *Engine) admitRemote(tx Transaction, a remoteAction) error {
	if e.remoteStopping.Load() && a.Kind != "stop" {
		return core.ErrDenied
	}
	if _, err := tx.Get(remoteActions, a.ID); err == nil {
		return core.ErrConflict
	} else if !errors.Is(err, core.ErrNotFound) {
		return err
	}
	active, err := rows[remoteAction](tx, remoteActive)
	if err != nil {
		return err
	}
	for _, v := range active {
		if !v.Target.sameWorkspace(a.Target) {
			return core.ErrConflict
		}
		if a.Kind == "stop" && (v.JobID != a.JobID || v.Kind != "stop" && v.Kind != "job_stop") {
			continue
		}
		if v.State == "Unknown" || v.Target != a.Target || v.State == "StopRequested" {
			return core.ErrOutcomeUnknown
		}
		if v.State == "Dispatched" && !(a.Agent && v.Agent && a.Kind != "job_input" && v.Kind != "job_input") {
			return core.ErrBusy
		}
		if v.job() && a.After != "" {
			return core.ErrBusy
		}
	}
	return saveRemote(tx, a)
}

// RemotePending only reads local state. It must be safe to call with a dead
// transport and it must never probe the peer or resume work.
func (e *Engine) RemotePending(ctx context.Context) (bool, error) {
	if e.remote == (remoteTarget{}) {
		return false, nil
	}
	active, err := list[remoteAction](ctx, e, remoteActive)
	if err != nil {
		return true, err
	}
	return slices.ContainsFunc(active, func(a remoteAction) bool { return a.Target != e.remote || a.State != "Running" }), nil
}

// RemoteOperations returns open operations and the last outcome of each kind.
func (e *Engine) RemoteOperations(ctx context.Context) ([]RemoteOperation, error) {
	out := []RemoteOperation{}
	err := e.store.View(ctx, func(tx Reader) error {
		active, err := rows[remoteAction](tx, remoteActive)
		if err != nil {
			return err
		}
		for _, v := range active {
			out = append(out, v.RemoteOperation)
		}
		recent, err := rows[RemoteOperation](tx, remoteRecent)
		if err != nil {
			return err
		}
		out = append(out, recent...)
		return nil
	})
	return out, err
}

func (e *Engine) beginRemoteTool(tx Transaction, t taskRow, c callRow) error {
	a := remoteAction{RemoteOperation: RemoteOperation{ID: c.Result.ActionID, Kind: c.Call.Tool.Name, State: "Dispatched"}, Target: e.remote, Agent: true, Scope: t.Scope, CallID: c.Result.CallID, Digest: effectTarget(c)}
	if a.Kind == "job_input" || a.Kind == "job_stop" {
		var req jobRequest
		if decode(c.Call.Args, &req) != nil {
			return core.ErrInvalid
		}
		j, err := get[jobRow](tx, "jobs", req.ID)
		if err != nil {
			return err
		}
		launch, err := get[remoteAction](tx, remoteActions, j.CallID)
		if err != nil || launch.Target != e.remote || launch.ProcessRef != j.ProcessRef || !launch.Agent {
			return core.ErrDenied
		}
		a.JobID, a.LaunchID = req.ID, launch.ID
	}
	return e.admitRemote(tx, a)
}

func settleRemoteTool(tx Transaction, c *callRow, source string) error {
	a, err := get[remoteAction](tx, remoteActions, c.Result.ActionID)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	} // rejected before dispatch
	if err != nil {
		return err
	}
	if !a.Agent || a.CallID != c.Result.CallID || a.Digest != effectTarget(*c) {
		return core.ErrConflict
	}
	a.observe(source, c.Result.State)
	if c.Result.State == "Succeeded" && a.Kind == "job_stop" {
		launch, err := get[remoteAction](tx, remoteActions, a.LaunchID)
		if err != nil {
			return err
		}
		if launch.open() {
			if launch.StopID == "" {
				launch.StopID, a.State = a.ID, "StopRequested"
				if err = saveRemote(tx, launch); err != nil {
					return err
				}
			}
		} else {
			a.State, a.ExitCode = launch.State, launch.ExitCode
		}
	}
	if c.Result.State == "Succeeded" && a.Kind == "exec_command" {
		var reply jobReply
		if decode(c.Result.Data, &reply) == nil && reply.ID != "" {
			job, err := get[jobRow](tx, "jobs", reply.ID)
			if err != nil {
				return err
			}
			if job.CallID != a.CallID {
				return core.ErrConflict
			}
			a.JobID, a.ProcessRef, a.State, a.ExitCode = job.ID, job.ProcessRef, job.State, job.ExitCode
		}
	}
	return saveRemote(tx, a)
}

// ReconcileRemote queries only the original actions. It never calls Run or
// ApplyChange. First recover launch receipts, then verify actual job exits.
func (e *Engine) ReconcileRemote(ctx context.Context) error {
	if e.remote == (remoteTarget{}) {
		return nil
	}
	r, err := e.remoteRunner()
	if err != nil {
		return err
	}
	active, err := list[remoteAction](ctx, e, remoteActive)
	if err != nil {
		return err
	}
	for _, a := range active {
		if !a.Target.sameWorkspace(e.remote) {
			return core.ErrConflict
		}
		if a.job() || a.State == "StopRequested" {
			continue
		}
		if a.Agent {
			c, er := read[callRow](ctx, e, "tool_calls", a.CallID)
			if er == nil && c.Result.State == "Unknown" && c.Result.ActionID == a.ID && a.Digest == effectTarget(c) {
				_, _ = e.reconcileEffect(ctx, c)
			}
			continue
		}
		result, er := r.Reconcile(ctx, a.ID)
		if er != nil || !validRemoteResult(a, result) {
			continue
		}
		if a.After != "" {
			er = e.finishChange(ctx, a, result, "reconcile")
		} else {
			_, er = e.finishTerminal(ctx, a, result, "reconcile")
		}
		if er != nil && !errors.Is(er, core.ErrOutcomeUnknown) {
			return er
		}
	}
	return e.verifyRemoteJobs(ctx, false)
}

func validRemoteResult(a remoteAction, v core.ToolResult) bool {
	if v.ActionID != a.ID || v.CallID != a.CallID || len(v.Data) > 0 && !json.Valid(v.Data) {
		return false
	}
	return v.State == "Succeeded" || v.State == "Denied" || v.State == "Failed" || v.State == "Cancelled"
}

// A missing or malformed reply is not evidence of failure. Only definitive
// runner rejections may clear an intent without a later reconciliation.
func (a remoteAction) result(data json.RawMessage, err error) core.ToolResult {
	v := core.ToolResult{ActionID: a.ID, CallID: a.CallID, State: "Succeeded", Data: data}
	switch {
	case err == nil:
	case errors.Is(err, core.ErrOutcomeUnknown), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		v.State = "Unknown"
	case errors.Is(err, core.ErrDenied):
		v.State = "Denied"
	case errors.Is(err, core.ErrInvalid), errors.Is(err, core.ErrUnsupported), errors.Is(err, core.ErrConflict), errors.Is(err, core.ErrBusy), errors.Is(err, core.ErrLimit):
		v.State = "Failed"
	default:
		v.State = "Unknown"
	}
	return v
}
