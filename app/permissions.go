package app

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Scope changes issue a new grant id. Retaining the old receipt lets callers
// distinguish a superseded authorization from an active one.
type scopeGrant struct {
	ID, Scope, State, Reason string
	Mode                     core.AccessMode
	Version                  int64
}

func (s policyService) Set(ctx context.Context, scope string, mode core.AccessMode, opts ...Option) (Receipt, error) {
	if strings.TrimSpace(scope) == "" || !core.ValidMode(mode) {
		return Receipt{}, core.ErrInvalid
	}
	if modeLevel(mode) > modeLevel(s.cfg.Mode) {
		return Receipt{}, core.ErrDenied
	}
	return mutate(ctx, s.Engine, "policy.set", []string{scope, string(mode)}, opts, func(tx Transaction, o Option) (Receipt, error) {
		prev, err := get[scopeGrant](tx, "policy_scopes", scope)
		switch {
		case err == nil:
			if err := requireVersion(o, prev.Version); err != nil {
				return Receipt{}, err
			}
			if modeLevel(mode) > modeLevel(prev.Mode) {
				return Receipt{}, core.ErrDenied
			}
			prev.State = "Superseded"
			if err := put(tx, "policy_grants", prev.ID, prev); err != nil {
				return Receipt{}, err
			}
		case !errors.Is(err, core.ErrNotFound):
			return Receipt{}, err
		case o.version != 0:
			return Receipt{}, core.ErrConflict
		}
		current := scopeGrant{ID: uid(), Scope: scope, Mode: mode, State: "Active", Version: prev.Version + 1}
		if err := put(tx, "policy_scopes", scope, current); err != nil {
			return Receipt{}, err
		}
		if err := put(tx, "policy_grants", current.ID, current); err != nil {
			return Receipt{}, err
		}
		return receipt(current.ID, current.State, current.Version), revokeScopeGrants(tx, scope)
	})
}

func (s policyService) Revoke(ctx context.Context, id, reason string, opts ...Option) (Receipt, error) {
	if id == "" || strings.TrimSpace(reason) == "" {
		return Receipt{}, core.ErrInvalid
	}
	return mutate(ctx, s.Engine, "policy.revoke", []string{id, reason}, opts, func(tx Transaction, o Option) (Receipt, error) {
		if strings.HasPrefix(id, "grant/") {
			return revokeActionGrant(tx, id, o)
		}
		grant, err := get[scopeGrant](tx, "policy_grants", id)
		if err != nil {
			return Receipt{}, err
		}
		if o.version != 0 && o.version != grant.Version {
			return Receipt{}, core.ErrConflict
		}
		if grant.State == "Revoked" {
			return receipt(id, grant.State, grant.Version), nil
		}
		current, err := get[scopeGrant](tx, "policy_scopes", grant.Scope)
		if err != nil {
			return Receipt{}, err
		}
		if current.ID != id || grant.State != "Active" {
			return Receipt{}, core.ErrConflict
		}
		grant.Mode = core.ReadOnly
		grant.State = "Revoked"
		grant.Reason = reason
		grant.Version++
		if err := put(tx, "policy_scopes", grant.Scope, grant); err != nil {
			return Receipt{}, err
		}
		if err := put(tx, "policy_grants", grant.ID, grant); err != nil {
			return Receipt{}, err
		}
		return receipt(id, grant.State, grant.Version), revokeScopeGrants(tx, grant.Scope)
	})
}

// An invalid ceiling must never expand the host authorization.
func limitMode(mode core.AccessMode, ceilings ...core.AccessMode) core.AccessMode {
	for _, ceiling := range ceilings {
		if modeLevel(ceiling) < modeLevel(mode) {
			mode = ceiling
		}
	}
	if !core.ValidMode(mode) {
		return core.ReadOnly
	}
	return mode
}

func scopedMode(r Reader, scope string, mode core.AccessMode) (core.AccessMode, error) {
	if scope == "" {
		return mode, nil
	}
	policy, err := get[scopeGrant](r, "policy_scopes", scope)
	if errors.Is(err, core.ErrNotFound) {
		return mode, nil
	}
	if err != nil {
		return "", err
	}
	if !core.ValidMode(policy.Mode) || policy.Scope != scope {
		return "", core.ErrDenied
	}
	return limitMode(mode, policy.Mode), nil
}

// Recovery and retry use the current policy and the original session and
// task ceilings, including when the host was restarted with a broader mode.
func (e *Engine) attemptMode(r Reader, t taskRow) (core.AccessMode, error) {
	mode := limitMode(e.cfg.Mode, t.Mode)
	if t.SessionID != "" {
		session, err := get[sessionRow](r, "sessions", t.SessionID)
		if err != nil {
			return "", err
		}
		if session.Scope != t.Scope {
			return "", core.ErrDenied
		}
		mode = limitMode(mode, session.AccessMode)
	}
	if t.ParentID != "" {
		parent, err := get[taskRow](r, "tasks", t.ParentID)
		if err != nil {
			return "", err
		}
		if parent.RunID != t.RunID || parent.SessionID != t.SessionID {
			return "", core.ErrDenied
		}
		mode = limitMode(mode, parent.Mode)
	}
	return scopedMode(r, t.Scope, mode)
}

func (e *Engine) effectiveMode(ctx context.Context, t taskRow) (core.AccessMode, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	mode := limitMode(e.cfg.Mode, t.Mode)
	if t.Scope == "" {
		return mode, nil
	}
	err := e.store.View(ctx, func(r Reader) error {
		var err error
		mode, err = scopedMode(r, t.Scope, mode)
		return err
	})
	return mode, err
}

// A role or isolation can narrow execution rights without removing the
// parent's reviewer. Keep the actual mode for Core's hard limits, evidence,
// sandbox and runner. Only an otherwise allowed operation can become review.
func (t taskRow) requiresReview(mode core.AccessMode) bool {
	return t.InheritedReview || mode == core.AutoApprove
}

func (t taskRow) authorize(ctx context.Context, tc core.ToolContext, runner core.Runner, policy core.Authorizer) (core.Decision, error) {
	if spec, ok := appTools[tc.Call.Tool.Name]; ok {
		if spec.def.Ref != tc.Call.Tool {
			return core.Decision{Verdict: "deny", Reason: "tool version unavailable"}, nil
		}
		if spec.writes && tc.Mode == core.ReadOnly {
			return core.Decision{Verdict: "deny", Reason: "read-only workspace"}, nil
		}
	}
	d, err := core.AuthorizeTool(ctx, tc, runner, policy)
	if err == nil && d.Verdict == "allow" && t.requiresReview(tc.Mode) {
		d.Verdict = core.VerdictReview
	}
	return d, err
}

func (s policyService) Check(ctx context.Context, taskID string, call core.ToolCall) (core.Decision, error) {
	t, err := read[taskRow](ctx, s.Engine, "tasks", taskID)
	if err != nil {
		return core.Decision{}, err
	}
	if s.needsLoad(call.Tool) && !hasRef(t.Loaded, call.Tool) {
		return core.Decision{Verdict: "deny", Reason: "tool not loaded"}, nil
	}
	call.Args, err = s.bindDefaultShell(ctx, t, call)
	if err != nil {
		return core.Decision{}, err
	}
	return s.checkTool(ctx, t, call)
}

// Only direct host calls can still need a default. Model calls already carry
// the shell from their request. Never consult preferences on a replay or grant.
func (e *Engine) bindDefaultShell(ctx context.Context, t taskRow, call core.ToolCall) (json.RawMessage, error) {
	if call.Tool.Name != "exec_command" || t.Cancel || !hasRef(t.Tools, call.Tool) {
		return call.Args, nil
	}
	if len(call.Args) > core.MaxToolBytes {
		return nil, core.ErrLimit
	}
	var args map[string]json.RawMessage
	if decode(call.Args, &args) != nil {
		return nil, core.ErrInvalid
	}
	if args["command"] == nil || args["shell"] != nil {
		return call.Args, nil
	}
	def, err := e.toolDefinition(ctx, t, call.Tool)
	if err != nil {
		return nil, err
	}
	mode, err := e.effectiveMode(ctx, t)
	if err != nil {
		return nil, err
	}
	if !e.commandsAvailable(mode) {
		return nil, core.ErrDenied
	}
	return core.BindCommandShell(core.CommandToolForRunner(def, mode, e.cfg.Runner), call.Args)
}

func (e *Engine) checkTool(ctx context.Context, t taskRow, call core.ToolCall) (core.Decision, error) {
	return e.checkBoundTool(ctx, t, call, &toolCheck{}, e.cfg.Policy)
}

func (e *Engine) checkBoundTool(ctx context.Context, t taskRow, call core.ToolCall, check *toolCheck, policy core.Authorizer) (core.Decision, error) {
	if t.Cancel || !hasRef(t.Tools, call.Tool) || isTodo(call.Tool.Name) && ctx.Value(childIdentity{}) != nil {
		return core.Decision{Verdict: "deny", Reason: "tool not available to this task"}, nil
	}
	def, err := e.toolDefinition(ctx, t, call.Tool)
	if err != nil {
		if errors.Is(err, core.ErrUnsupported) || errors.Is(err, core.ErrDenied) || errors.Is(err, core.ErrNotFound) {
			return core.Decision{Verdict: "deny", Reason: "tool version unavailable"}, nil
		}
		return core.Decision{}, err
	}
	if call.Tool.Name == "exec_command" {
		var input struct {
			Background, TTY bool
			WaitMS          *int64 `json:"wait_ms"`
		}
		if decode(call.Args, &input) != nil {
			return core.Decision{}, core.ErrInvalid
		}
		if (input.Background || input.TTY || input.WaitMS != nil) && !e.canManageJobs(t, input.TTY) {
			return core.Decision{Verdict: "deny", Reason: "missing job management tools"}, nil
		}
	}
	if err := ValidateToolArgs(def, call.Args); err != nil {
		return core.Decision{}, err
	}
	if isTodo(call.Tool.Name) {
		if err := e.checkTodoModel(ctx, t); err != nil {
			if errors.Is(err, core.ErrDenied) {
				return core.Decision{Verdict: "deny", Reason: "model does not support tools"}, nil
			}
			return core.Decision{}, err
		}
		run, err := e.Runs().Status(ctx, t.RunID)
		if err != nil {
			return core.Decision{}, err
		}
		if !todoRoot(t, run) || run.State != "Running" || t.State != "Running" {
			return core.Decision{Verdict: "deny", Reason: "checklists require an active workspace root"}, nil
		}
	}
	if call.Tool.Name == "agent_wait" {
		var in struct {
			IDs []string `json:"instance_ids"`
		}
		if decode(call.Args, &in) != nil || len(in.IDs) == 0 {
			return core.Decision{}, core.ErrInvalid
		}
		for _, child := range in.IDs {
			if !slices.Contains(t.Children, child) {
				return core.Decision{Verdict: "deny", Reason: "not a direct child"}, nil
			}
		}
	}
	call, err = policyToolCall(call)
	if err != nil {
		return core.Decision{}, err
	}
	err = e.store.View(ctx, func(r Reader) error {
		var er error
		check.authorization, er = e.toolAuthorization(r, t)
		return er
	})
	if err != nil {
		return core.Decision{}, err
	}
	mode := check.authorization.mode
	binding := &check.binding
	if err = e.validateAttempt(ctx, t); err != nil {
		return core.Decision{}, err
	}
	runner := e.cfg.Runner
	if commandTool(call) {
		err = e.store.View(ctx, func(r Reader) error {
			var er error
			*binding, er = e.bindCommand(r, t, call)
			return er
		})
		if errors.Is(err, core.ErrDenied) || errors.Is(err, core.ErrNotFound) {
			return core.Decision{Verdict: "deny", Reason: "command target unavailable"}, nil
		}
		if err != nil {
			return core.Decision{}, err
		}
		if mode != binding.Mode || !e.commandsAvailable(mode) {
			return core.Decision{Verdict: "deny", Reason: "commands unavailable"}, nil
		}
		if mode == core.WorkspaceWrite {
			runner = commandProbe{runner.(core.WorkspaceCommandRunner), binding}
		}
	}
	tc := t.toolContext(e.cfg.Root, mode, call, "")
	if call.Tool.Name == "read_file" || call.Tool.Name == "read_image" {
		runner, err = e.fileBroker(ctx, t, tc, binding)
		if err != nil {
			return core.Decision{}, err
		}
	}
	d, err := t.authorize(ctx, tc, runner, policy)
	if err == nil && d.Verdict != "deny" {
		if err = e.classifyReview(ctx, t, call, check); err != nil {
			return core.Decision{}, err
		}
		if d.Verdict == core.VerdictReview && (!check.review || binding.rule(call.Tool.Name)) {
			d.Verdict = "allow"
		}
	}
	if r, ok := e.cfg.Runner.(*local.Runner); ok && err == nil && call.Tool.Name == "exec_command" && d.Verdict != "deny" {
		binding.ProgramRevision, err = r.ProgramRevision(ctx, tc)
	}
	if err == nil && binding.Preflight.Verdict == "ask" && t.requiresReview(mode) {
		// A sandbox exception requires a separate human-only grant. A child
		// cannot substitute an escalated command for a reviewed sandboxed one.
		return core.Decision{Verdict: "deny", Reason: "sandbox escalation unavailable under automatic review"}, nil
	}
	return d, err
}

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
		if binding.Query.Revision != "" && e.bindLocalQuery(ctx, t, tc, runner) != binding.Query {
			return "target_changed"
		}
		if program, err := runner.ProgramRevision(ctx, tc); err != nil || program != binding.ProgramRevision {
			return "target_changed"
		}
	}
	if c.SourcesDigest != "" {
		sources := e.approvalSources(ctx, t, c.Call, c.CommandBinding.Mode)
		if sources.Digest != c.SourcesDigest {
			return "target_changed"
		}
		if c.reviewedFiles != nil {
			maps.Copy(c.reviewedFiles, sources.Versions)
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
// job scope and task ancestry. An auditable rule still consumes one review.
func (e *Engine) classifyReview(ctx context.Context, t taskRow, call core.ToolCall, check *toolCheck) error {
	if !t.requiresReview(check.authorization.mode) {
		return nil
	}
	check.review = true
	def, ok := BuiltinTool(call.Tool.Name)
	if !ok || def.Ref != call.Tool || e.handlers[call.Tool] != nil {
		return nil
	}
	_, external := e.cfg.Extensions.(MCPSource)
	external = external || len(e.cfg.MCPServers) > 0 || slices.ContainsFunc(t.Tools, isMCP)
	runner, localRunner := e.cfg.Runner.(*local.Runner)
	switch approval.RouteFor(call, external) {
	case approval.Direct:
		check.review = false
	case approval.WorkspaceRead:
		if e.cfg.Runner == nil || localRunner {
			normalized, err := core.NormalizeLocalFileCall(t.root(e.cfg.Root), call)
			if err == nil && core.AutomaticRead(normalized) {
				restricted, err := e.restrictedReview(ctx, t, approval.ReadNeedsReview)
				if err != nil || restricted {
					return err
				}
				check.automaticRead = true
				check.review = false
			}
		}
	case approval.LocalQuery:
		if localRunner && check.authorization.mode == core.AutoApprove {
			tc := t.toolContext(e.cfg.Root, check.authorization.mode, call, "")
			if approval.Classify(call.Tool.Name, call.Args).Query == "" {
				return nil
			}
			restricted, err := e.restrictedReview(ctx, t, approval.QueryNeedsReview)
			if err != nil || restricted {
				return err
			}
			check.binding.Query = e.bindLocalQuery(ctx, t, tc, runner)
		}
	case approval.JobOutput:
		if !localRunner {
			return nil
		}
		return e.store.View(ctx, func(r Reader) error {
			gen, err := e.approvedJobGeneration(r, t, call, check.authorization)
			check.binding.JobGeneration = gen
			return err
		})
	}
	return nil
}

func (e *Engine) approvedJobGeneration(r Reader, t taskRow, call core.ToolCall, auth toolAuthorization) (string, error) {
	var req jobRequest
	if decode(call.Args, &req) != nil {
		return "", nil
	}
	j, err := get[jobRow](r, "jobs", req.ID)
	if errors.Is(err, core.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !j.Reviewed || j.ID != req.ID || j.Remote || j.State == "Unknown" || j.TTY {
		return "", nil
	}
	visible, err := e.mayUseJob(r, t, j)
	if err != nil || !visible {
		return "", err
	}
	launch, err := get[callRow](r, "tool_calls", j.CallID)
	if err != nil {
		return "", err
	}
	if launch.TaskID != t.ID || launch.RunID != t.RunID || launch.ReviewID == "" || launch.CommandBinding.Attempt != t.Attempt {
		return "", nil
	}
	review, err := get[ApprovalReview](r, "approval_reviews", launch.ReviewID)
	if errors.Is(err, core.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !approval.SameJob(review, t.ID, t.RunID, j.CallID, auth.policyID, auth.policyRevision, t.InstructionVersion, auth.mode) {
		return "", nil
	}
	return jobGeneration(j), nil
}

func (b commandBinding) rule(name string) bool {
	return name == "exec_command" && b.Query.Revision != "" || name == "job_output" && b.JobGeneration != ""
}

func (e *Engine) bindLocalQuery(ctx context.Context, t taskRow, tc core.ToolContext, runner *local.Runner) local.QueryBinding {
	op := approval.Classify(tc.Call.Tool.Name, tc.Call.Args)
	if op.Query == "" {
		return local.QueryBinding{}
	}
	q := runner.BindQuery(ctx, tc, op.Query)
	if q.Revision != "" && op.ReadPath != "" {
		page, err := e.readApprovalFile(ctx, t, tc.Mode, op.ReadPath)
		if err != nil || page.Version == "" {
			return local.QueryBinding{}
		}
		q.ReadPath, q.ReadVersion = op.ReadPath, page.Version
	}
	if q.Revision != "" && op.ListPath != "" {
		if _, _, err := e.approvalReadContext(ctx, t, tc.Mode, "list_dir", op.ListPath); err != nil {
			return local.QueryBinding{}
		}
		q.ListPath = op.ListPath
		q.ReadVersion = runner.ListingRevision(ctx, op.ListPath)
		if q.ReadVersion == "" {
			return local.QueryBinding{}
		}
	}
	return q
}
