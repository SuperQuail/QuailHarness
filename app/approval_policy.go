package app

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Capture the authorization that the host policy actually saw. The policy and
// workspace probes run outside the writer transaction, so a new grant or task
// attempt must not inherit their decision. Progress and inbox notices are OK.
type toolAuthorization struct {
	task, run, session, scope, root string
	controller                      string
	workspace                       core.WorkspaceRef
	attempt                         int
	instruction                     int64
	mode                            core.AccessMode
	inherited                       bool
	policyID                        string
	policyRevision                  int64
}

func (e *Engine) toolAuthorization(r Reader, t taskRow) (toolAuthorization, error) {
	a := toolAuthorization{
		task: t.ID, run: t.RunID, session: t.SessionID, scope: t.Scope, root: t.root(e.cfg.Root),
		workspace: t.Workspace, attempt: t.Attempt, instruction: t.InstructionVersion, inherited: t.InheritedReview, controller: t.Controller,
	}
	var err error
	a.mode, err = e.attemptMode(r, t)
	if err == nil {
		a.policyID, a.policyRevision, err = scopePolicy(r, t.Scope)
	}
	return a, err
}

// A policy restricting a role must see the same effective name on preflight,
// retry and dispatch, including a model call that omitted the default role.
func policyToolCall(call core.ToolCall) (core.ToolCall, error) {
	if call.Tool.Name == "agent_spawn" {
		var args map[string]json.RawMessage
		if err := decode(call.Args, &args); err != nil || args == nil {
			return core.ToolCall{}, core.ErrInvalid
		}
		if _, ok := args["role"]; !ok {
			args["role"] = raw("default")
			call.Args = raw(args)
		}
	}
	return call, nil
}

// The host policy and local command target may change independently of the
// stored grant. Recheck both outside the store. The runner still verifies
// the actual program and environment immediately before launch.
// A new host ask cannot be satisfied by confirming the reviewer's own ask.
func (e *Engine) reviewedHostPolicy(ctx context.Context, t taskRow, mode core.AccessMode, c callRow) string {
	if runner, ok := e.cfg.Runner.(*local.Runner); ok && c.Call.Tool.Name == "exec_command" {
		binding := c.CommandBinding
		if binding.EnvironmentRevision != runner.CommandRevision() {
			return "target_changed"
		}
		tc := t.toolContext(e.cfg.Root, binding.Mode, c.Call, "")
		if program, err := runner.ProgramRevision(ctx, tc); err != nil || program != binding.ProgramRevision {
			return "target_changed"
		}
	}
	if e.cfg.Policy == nil {
		return ""
	}
	call, err := policyToolCall(c.Call)
	if err != nil {
		return "arguments_changed"
	}
	call.Args = slices.Clone(call.Args)
	d, err := e.cfg.Policy.Authorize(ctx, t.toolContext(e.cfg.Root, mode, call, ""))
	if err == nil && (d.Verdict == "allow" || d.Verdict == "ask" && c.HostConfirmation && c.GrantID != "" && c.GrantID == grantKey(c.Result.ApprovalID)) {
		return ""
	}
	return "policy_changed"
}

type toolCheck struct {
	authorization toolAuthorization
	binding       commandBinding
	automaticRead bool
	review        bool // Independent of a host's extra human confirmation.
}

// Only the exact built-in routes below have deterministic approval rules.
// Keep the normal visibility checks in the handlers, including child ownership,
// job scope and task ancestry. Reading saved output still requires review.
func (e *Engine) classifyReview(t taskRow, call core.ToolCall, check *toolCheck) {
	if !t.requiresReview(check.authorization.mode) {
		return
	}
	check.review = true
	def, ok := BuiltinTool(call.Tool.Name)
	if !ok || def.Ref != call.Tool || e.handlers[call.Tool] != nil {
		return
	}
	switch call.Tool.Name {
	case "agent_wait", "agent_list", "task_list", "job_list", "todo_list", "todo_write":
		check.review = false
	case "tool_search":
		// Search can discover remote catalogs and bind new tools. Only a
		// local query, never a selection or remote lookup, is exempt.
		var in struct {
			Query  string
			Select *core.ToolRef
		}
		_, external := e.cfg.Extensions.(MCPSource)
		if !external && len(e.cfg.MCPServers) == 0 && !slices.ContainsFunc(t.Tools, isMCP) &&
			decode(call.Args, &in) == nil && in.Query != "" && in.Select == nil {
			check.review = false
		}
	case "read_file", "read_image", "grep", "glob", "list_dir":
		_, localRunner := e.cfg.Runner.(*local.Runner)
		if e.cfg.Runner != nil && !localRunner {
			return
		}
		call, err := core.NormalizeLocalFileCall(t.root(e.cfg.Root), call)
		if err == nil && core.AutomaticRead(call) {
			check.automaticRead = true
			check.review = false
		}
	}
}
