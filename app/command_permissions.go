package app

import (
	"context"
	"encoding/json"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Keep the runner's decision separate from a host policy's additional ask.
// Epoch prevents a new engine from inheriting a pending sandbox exception.
type commandBinding struct {
	File                              local.ReadTarget
	FileGrant                         string
	Mode                              core.AccessMode
	Scope, SessionID, Epoch, PolicyID string
	PolicyRevision                    int64
	Attempt                           int
	Preflight                         core.Decision
	JobGeneration                     string
	EnvironmentRevision               string
	ProgramRevision                   string
	Query                             local.QueryBinding `json:",omitzero"`
}

func commandTool(call core.ToolCall) bool {
	return call.Tool.Name == "exec_command" || call.Tool.Name == "job_input"
}

// Only fixed guidance reaches the model. Never forward raw process errors,
// the workspace path, environment variables or a host search listing.
func commandFailureHint(code string) string {
	switch code {
	case "queue_timeout":
		return "The command was not started because its queue deadline elapsed."
	case "executable_not_found":
		return "The executable was not found. Check its name or ask the user to verify the tool search paths in execution settings."
	case "shell_not_found":
		return "The selected shell is unavailable. Use argv for a direct program call or ask the user to change the selected shell."
	case "checkpoint_failed":
		return "The command did not start. Check workspace snapshot storage and file access before retrying."
	case "checkpoint_timeout":
		return "The command did not start. Review workspace size and snapshot performance before trying again. Increasing timeout_ms will not extend the snapshot deadline."
	case "sandbox_access_denied":
		return "The sandbox could not access the program or a dependency. Check access before requesting any one-time approval. Do not retry automatically."
	case "process_start_failed":
		return "The process could not start. Check the executable and working directory before retrying."
	}
	return ""
}

func (e *Engine) commandsAvailable(mode core.AccessMode) bool {
	return e.cfg.Runner != nil && (mode == core.FullAccess || mode == core.AutoApprove || mode == core.WorkspaceWrite && core.SupportsWorkspaceCommands(e.cfg.Runner))
}

// Observe the exact preflight used by Core, without probing a mutable path twice.
type commandProbe struct {
	core.WorkspaceCommandRunner
	binding *commandBinding
}

func (p commandProbe) CheckWorkspaceCommand(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
	d, err := p.WorkspaceCommandRunner.CheckWorkspaceCommand(ctx, tc)
	p.binding.Preflight = d
	return d, err
}

func (e *Engine) bindCommand(r Reader, t taskRow, call core.ToolCall) (commandBinding, error) {
	mode, err := e.attemptMode(r, t)
	if err != nil {
		return commandBinding{}, err
	}
	policy, revision, err := scopePolicy(r, t.Scope)
	b := commandBinding{Mode: mode, Scope: t.Scope, SessionID: t.SessionID, Attempt: t.Attempt, PolicyID: policy, PolicyRevision: revision}
	if runner, ok := e.cfg.Runner.(*local.Runner); ok && call.Tool.Name == "exec_command" {
		b.EnvironmentRevision = runner.CommandRevision()
	}
	if mode == core.WorkspaceWrite {
		b.Epoch = e.commandEpoch
		if call.Tool.Name == "job_input" && err == nil {
			var input jobRequest
			if decode(call.Args, &input) != nil {
				return b, core.ErrInvalid
			}
			job, err := get[jobRow](r, "jobs", input.ID)
			if err != nil {
				return b, err
			}
			visible, err := e.mayUseJob(r, t, job)
			if err != nil {
				return b, err
			}
			if !visible || !job.TTY || job.State != "Running" || input.ID != job.ID {
				return b, core.ErrDenied
			}
			launch, err := get[callRow](r, "tool_calls", job.CallID)
			if err != nil {
				return b, err
			}
			origin := launch.CommandBinding
			if launch.WorkspaceEscalation || origin.Mode != core.WorkspaceWrite || origin.Preflight.Verdict != "allow" || origin.Scope != t.Scope || origin.Epoch != b.Epoch {
				return b, core.ErrDenied
			}
			b.JobGeneration = jobGeneration(job)
		}
	}
	return b, err
}

func (e *Engine) checkCommandBinding(r Reader, t taskRow, c callRow) error {
	b, err := e.bindCommand(r, t, c.Call)
	if err != nil {
		return err
	}
	b.Preflight = c.CommandBinding.Preflight
	// The program is resolved and rechecked by the runner outside this
	// transaction, using the final environment passed to the process.
	b.ProgramRevision = c.CommandBinding.ProgramRevision
	b.Query = c.CommandBinding.Query
	if b != c.CommandBinding || !e.commandsAvailable(b.Mode) || t.ID != c.TaskID || t.RunID != c.RunID || t.Workspace != c.Workspace || c.Root != t.root(e.cfg.Root) || b.PolicyID != c.PolicyID || b.PolicyRevision != c.PolicyRevision || !c.Effect || !hasRef(t.Tools, c.Call.Tool) || e.needsLoad(c.Call.Tool) && !hasRef(t.Loaded, c.Call.Tool) {
		return core.ErrDenied
	}
	if b.Mode == core.WorkspaceWrite {
		if c.WorkspaceEscalation {
			if c.Call.Tool.Name != "exec_command" || b.Preflight.Verdict != "ask" || c.Result.ApprovalID == "" || c.ReviewID != "" {
				return core.ErrDenied
			}
		} else if b.Preflight.Verdict != "allow" {
			return core.ErrDenied
		}
	} else if c.WorkspaceEscalation {
		return core.ErrDenied
	}
	return nil
}

func (c callRow) matchesCommandApproval(ap approvalRow) bool {
	return ap.ID == c.Result.ApprovalID && ap.TaskID == c.TaskID && ap.CallID == c.Result.CallID && ap.RunID == c.RunID && ap.Scope == c.CommandBinding.Scope && ap.PolicyID == c.PolicyID && ap.Root == c.Root && ap.WorkspaceEscalation == c.WorkspaceEscalation && ap.TargetHash == effectTarget(c) && string(raw(c.Call.Args)) == string(raw(json.RawMessage(ap.Command)))
}

// Core preflights again at dispatch. Check the grant after that callback,
// so even revocation during a slow filesystem probe takes effect.
type boundCommandRunner struct {
	commandProbe
	engine *Engine
	call   callRow
}

func (r boundCommandRunner) ManagesCommandTimeout() bool {
	timed, ok := r.WorkspaceCommandRunner.(core.CommandTimeoutRunner)
	return ok && timed.ManagesCommandTimeout()
}

func (r boundCommandRunner) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if r.binding.Preflight != r.call.CommandBinding.Preflight {
		return nil, core.ErrDenied
	}
	if err := r.engine.verifyWorkspaceDispatch(ctx, r.call); err != nil {
		return nil, err
	}
	return r.WorkspaceCommandRunner.Run(ctx, tc)
}
func (e *Engine) runCommand(ctx context.Context, c callRow, tc core.ToolContext, jobs bool) (json.RawMessage, error) {
	if tc.Mode != c.CommandBinding.Mode {
		return nil, core.ErrDenied
	}
	runner := e.cfg.Runner
	if c.CommandBinding.Query.Revision != "" {
		ctx = local.WithQuery(ctx, c.CommandBinding.Query)
	}
	if c.CommandBinding.EnvironmentRevision != "" {
		ctx = local.WithCommandRevision(ctx, c.CommandBinding.EnvironmentRevision)
	}
	if c.CommandBinding.ProgramRevision != "" {
		ctx = local.WithProgramRevision(ctx, c.CommandBinding.ProgramRevision)
	}
	if tc.Mode == core.WorkspaceWrite {
		w, ok := runner.(core.WorkspaceCommandRunner)
		if !ok {
			return nil, core.ErrDenied
		}
		runner = boundCommandRunner{commandProbe{w, &commandBinding{}}, e, c}
		tc.WorkspaceEscalated = c.WorkspaceEscalation
		jobs = jobs && !tc.WorkspaceEscalated
	}
	return core.RunBuiltin(ctx, runner, tc, jobs)
}
func (e *Engine) verifyWorkspaceDispatch(ctx context.Context, c callRow) error {
	return e.store.View(ctx, func(r Reader) error {
		task, err := get[taskRow](r, "tasks", c.TaskID)
		if err != nil {
			return err
		}
		if task.InstructionVersion != c.InstructionVersion || task.Workspace != c.Workspace || task.root(e.cfg.Root) != c.Root || !hasRef(task.Tools, c.Call.Tool) {
			return core.ErrDenied
		}
		if commandTool(c.Call) {
			if err = e.checkCommandBinding(r, task, c); err != nil {
				return err
			}
		} else {
			policy, rev, err := scopePolicy(r, task.Scope)
			if err != nil {
				return err
			}
			mode, err := e.attemptMode(r, task)
			if err != nil || mode == core.ReadOnly || c.PolicyID != policy || c.PolicyRevision != rev {
				return core.ErrDenied
			}
		}
		if err = checkLease(r, task); err != nil {
			return err
		}
		cur, err := get[callRow](r, "tool_calls", c.Result.CallID)
		if err != nil {
			return err
		}
		run, err := get[runRow](r, "runs", c.RunID)
		if err != nil {
			return err
		}
		if run.State != "Running" || task.Cancel || terminal(task.State) || cur.EffectState != "Dispatched" || cur.Result.State != "Running" || cur.Result.ApprovalID != c.Result.ApprovalID || cur.GrantID != c.GrantID || effectTarget(cur) != effectTarget(c) {
			return core.ErrDenied
		}
		if c.Result.ApprovalID == "" {
			return nil
		}
		g, err := get[grantRow](r, "grants", c.GrantID)
		if err != nil {
			return err
		}
		if g.Used != 1 || g.MaxUses != 1 || g.RevokedAt != nil || !g.ExpiresAt.IsZero() && !now().Before(g.ExpiresAt) ||
			g.TargetHash != effectTarget(c) || g.ID != grantKey(c.Result.ApprovalID) || g.ID != c.GrantID ||
			g.PolicyID != c.PolicyID || g.TaskID != c.TaskID || g.ApprovalID != c.Result.ApprovalID || g.Capability != c.Call.Tool.Name {
			return core.ErrDenied
		}
		return nil
	})
}
