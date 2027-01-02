package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
)

// AuthorizeTool applies Core's hard limits, then the built-in access matrix.
// A built-in deny is final: a host policy cannot approve or ask for it. For an
// allow or review baseline, a host policy may deny the call or explicitly ask
// for approval; a host allow never lifts the baseline. AutoApprove returns
// VerdictReview for every allowed-shape call. The host must resolve it before
// dispatch, using a trusted built-in rule or an independent reviewer.
func AuthorizeTool(ctx context.Context, tc ToolContext, runner Runner, policy Authorizer) (Decision, error) {
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	tc.WorkspaceEscalated = false
	name := tc.Call.Tool.Name
	baseline := baselineDecision(name, tc.Mode)
	deny := func(reason string) (Decision, error) { return Decision{Verdict: "deny", Reason: reason}, nil }
	if !ValidMode(tc.Mode) {
		return deny("invalid access mode")
	}
	if name == "exec_command" || name == "job_input" {
		if runner == nil {
			return deny("commands need a runner")
		}
		if err := ValidateToolArgs(builtins[name].def, tc.Call.Args); err != nil {
			if errors.Is(err, ErrDenied) {
				return deny("command path outside workspace")
			}
			return Decision{}, err
		}
		var err error
		baseline, err = commandDecision(ctx, tc, runner)
		if err != nil {
			return Decision{}, err
		}
	} else if _, ok := builtins[name]; ok && !ManagedTool(name) {
		if tc.Root == "" && runner == nil {
			return deny("no workspace or runner")
		}
		if LocalFileRunner(runner) {
			var err error
			tc.Call, err = NormalizeLocalFileCall(tc.Root, tc.Call)
			if errors.Is(err, ErrDenied) {
				return deny("path outside workspace")
			}
			if err != nil {
				return Decision{}, err
			}
		}
		var in fileArgs
		if json.Unmarshal(tc.Call.Args, &in) != nil {
			return Decision{}, ErrInvalid
		}
		if (name == "read_file" || name == "read_image") && in.Path != "" && !localPath(in.Path) && tc.Mode == WorkspaceWrite {
			if broker, ok := runner.(interface{ ExternalReadDecision() Decision }); ok {
				baseline = broker.ExternalReadDecision()
				if baseline.Verdict != "ask" && baseline.Verdict != "allow" {
					return deny("external read not granted")
				}
				in.Path = ""
			}
		}
		for _, p := range []string{in.Path, in.From, in.To} {
			if p != "" && !localPath(p) {
				return deny("path outside workspace")
			}
		}
		for p := range in.Baselines {
			if !localPath(p) {
				return deny("path outside workspace")
			}
		}
	}
	if baseline.Verdict == "deny" {
		return baseline, nil
	}
	if policy != nil {
		tc.Call.Args = bytes.Clone(tc.Call.Args)
		d, err := policy.Authorize(ctx, tc)
		if err != nil {
			return Decision{}, err
		}
		if err := ctx.Err(); err != nil {
			return Decision{}, err
		}
		switch d.Verdict {
		case "ask":
			if baseline.Verdict == "ask" {
				return baseline, nil
			}
			return d, nil
		case "deny":
			return d, nil
		case "allow":
			return baseline, nil
		default:
			return deny("unknown host verdict")
		}
	}
	return baseline, nil
}

// commandDecision runs after argument validation at both authorization and
// dispatch. A host policy asking for review cannot grant sandbox escape.
func commandDecision(ctx context.Context, tc ToolContext, runner Runner) (Decision, error) {
	name := tc.Call.Tool.Name
	var cmd commandArgs
	if name == "exec_command" && json.Unmarshal(tc.Call.Args, &cmd) != nil {
		return Decision{}, ErrInvalid
	}
	if tc.Mode != WorkspaceWrite {
		if cmd.SandboxPermissions != "" {
			return Decision{Verdict: "deny", Reason: "sandbox requests require workspace_write"}, nil
		}
		return baselineDecision(name, tc.Mode), nil
	}
	r, ok := runner.(WorkspaceCommandRunner)
	if !ok {
		return Decision{Verdict: "deny", Reason: "workspace command sandbox unavailable"}, nil
	}
	tc.WorkspaceEscalated = false
	tc.Call.Args = bytes.Clone(tc.Call.Args)
	d, err := r.CheckWorkspaceCommand(ctx, tc)
	if err != nil {
		return Decision{}, err
	}
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	switch d.Verdict {
	case "deny":
	case "allow":
		if cmd.SandboxPermissions != "" {
			return Decision{Verdict: "deny", Reason: "runner did not request escalation review"}, nil
		}
	case "ask":
		if name != "exec_command" || cmd.Background || cmd.TTY {
			return Decision{Verdict: "deny", Reason: "only non-interactive foreground commands can be escalated"}, nil
		}
	default:
		return Decision{Verdict: "deny", Reason: "unknown workspace command verdict"}, nil
	}
	return d, nil
}

// baselineDecision returns the built-in mode decision after hard validation.
// Starting a command and writing to its stdin require the same access.
func baselineDecision(name string, mode AccessMode) Decision {
	if name == "exec_command" || name == "job_input" {
		switch mode {
		case AutoApprove:
			return Decision{Verdict: VerdictReview}
		case FullAccess:
			return Decision{Verdict: "allow"}
		default:
			return Decision{Verdict: "deny", Reason: "commands are disabled in this access mode"}
		}
	}
	switch mode {
	case ReadOnly:
		if WriteTool(name) || name == "job_stop" {
			return Decision{Verdict: "deny", Reason: "read-only workspace"}
		}
	case WorkspaceWrite:
	case AutoApprove:
		return Decision{Verdict: VerdictReview}
	case FullAccess:
	default:
		return Decision{Verdict: "deny", Reason: "invalid access mode"}
	}
	return Decision{Verdict: "allow"}
}
