package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/superquail/quailharness/core"
)

const sandboxHint = "If sandbox access was the cause, check for prior effects before requesting one-time human approval in a new foreground call with sandbox_permissions=require_escalated and a specific justification. Never retry automatically."

func (j *job) canInput(mode core.AccessMode) bool {
	if !j.tty {
		return false
	}
	switch mode {
	case core.WorkspaceWrite:
		return j.mode == core.WorkspaceWrite && j.sandbox
	case core.AutoApprove:
		// App reviews both launch and each subsequent input independently.
		return j.mode == core.AutoApprove
	case core.FullAccess:
		return true
	}
	return false
}

// CheckWorkspaceCommand performs no launch, sandbox setup or receipt reservation.
func (r *Runner) CheckWorkspaceCommand(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
	deny := core.Decision{Verdict: "deny", Reason: "Command is outside the permitted workspace policy."}
	if tc.Mode != core.WorkspaceWrite {
		return deny, nil
	}
	if err := r.begin(ctx); err != nil {
		return deny, err
	}
	defer r.workers.Done()
	r, err := r.route(ctx, tc)
	if err != nil {
		if errors.Is(err, core.ErrDenied) {
			return deny, nil
		}
		return deny, err
	}
	r, err = r.withPreferences(ctx)
	if err != nil {
		return deny, err
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return deny, os.ErrClosed
	}
	switch tc.Call.Tool.Name {
	case "exec_command":
		_, _, d, err := r.commandPolicy(tc)
		if errors.Is(err, core.ErrDenied) {
			return deny, nil
		}
		return d, err
	case "job_input":
		// The host may bind the private process reference after authorization.
		var in request
		if tc.WorkspaceEscalated || json.Unmarshal(tc.Call.Args, &in) != nil || in.Chars == "" {
			return deny, nil
		}
		r.mu.Lock()
		j := r.jobs[in.ID]
		r.mu.Unlock()
		if j == nil || j.scope != tc.Scope || j.owner != r.owner(tc) || !j.canInput(tc.Mode) || in.Ref != "" && in.Ref != j.ref {
			return deny, nil
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.background && !j.reaped && j.state == "Running" {
			return core.Decision{Verdict: "allow"}, nil
		}
	}
	return deny, nil
}

// Both authorization and launch classify the original arguments, independent
// of the host approval flag. Only launch consumes that flag.
func (r *Runner) commandPolicy(tc core.ToolContext) (command, string, core.Decision, error) {
	in := command{Timeout: 30000, Wait: 10000}
	deny := core.Decision{Verdict: "deny", Reason: "Host access is disabled by policy or unavailable for this command."}
	// The platform sandboxes grant the entire root. A parent shell could
	// otherwise write every checkout and the shared Git administration area.
	if r.WorktreesEnabled() && (tc.Workspace == (core.WorkspaceRef{}) || tc.WorkspaceEscalated) {
		return in, "", deny, nil
	}
	def, _ := core.BuiltinTool("exec_command")
	if err := core.ValidateToolArgs(def, tc.Call.Args); err != nil {
		return in, "", deny, err
	}
	if json.Unmarshal(tc.Call.Args, &in) != nil {
		return in, "", deny, core.ErrInvalid
	}
	dir, err := r.directory(in.Cwd)
	if err != nil {
		return in, "", deny, err
	}
	if in.Permissions != "" && (tc.Mode != core.WorkspaceWrite || in.Permissions != "require_escalated" || strings.TrimSpace(in.Justification) == "") {
		return in, dir, deny, nil
	}
	needsHost := r.needsHostShell(in)
	if needsHost && (r.cfg.Sandbox || r.WorktreesEnabled()) {
		return in, dir, deny, nil
	}
	if (tc.Mode == core.WorkspaceWrite || r.WorktreesEnabled()) && (in.Permissions != "" || needsHost || outsideCommand(r.cfg.Root, dir, in, r.cfg.Environment.Trusted...)) {
		if r.cfg.Sandbox || in.Background || in.TTY {
			return in, dir, deny, nil
		}
		reason := "This command will run once outside the workspace sandbox with host permissions. It may modify files outside the workspace."
		if needsHost {
			reason = "The selected shell is unavailable in the workspace sandbox. " + reason
		}
		return in, dir, core.Decision{Verdict: "ask", Reason: reason}, nil
	}
	return in, dir, core.Decision{Verdict: "allow"}, nil
}
