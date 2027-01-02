package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type callRow struct {
	AutomaticRead       bool               `json:",omitempty"`
	HostConfirmation    bool               `json:",omitempty"` // A separate host ask was approved for this call.
	RememberFile        bool               `json:",omitempty"`
	ParallelGroup       string             `json:",omitempty"`
	Queued              bool               `json:",omitempty"`
	Diagnostic          *commandDiagnostic `json:",omitempty"`
	InstructionVersion  int64
	CommandBinding      commandBinding
	WorkspaceEscalation bool
	HostSpawn           bool // The waiting host owns dispatch with the original SpawnOptions.
	RequestRef          string
	Workspace           core.WorkspaceRef
	TaskID, RunID       string
	Call                core.ToolCall
	Result              core.ToolResult
	Root                string
	PolicyID, GrantID   string
	PolicyRevision      int64
	Effect              bool
	EffectState         string
	DispatchedAt        *time.Time
	Receipts            []effectReceipt
	ModelCallID, TurnID string
	Ordinal             int
	ReviewID            string
}

type approvalRow struct {
	Approval
	RunID, Scope, State                     string
	PolicyID, ResolutionKey, DecisionReason string
	ResolvedAt                              time.Time
}

type Reconciler interface {
	Reconcile(context.Context, string) (core.ToolResult, error)
}

func (e *Engine) available(ctx context.Context, t taskRow, all bool, m core.LanguageModel) ([]core.ToolDef, error) {
	if !core.SupportsTools(m) {
		return nil, nil
	}
	mode, err := e.effectiveMode(ctx, t)
	if err != nil {
		return nil, err
	}
	run, err := read[runRow](ctx, e, "runs", t.RunID)
	if err != nil {
		return nil, err
	}
	var out []core.ToolDef
	var lookup mcpLookup
	for _, ref := range t.Tools {
		name := ref.Name
		if isTodo(name) && (ctx.Value(childIdentity{}) != nil || !todoRoot(t, run.Run)) {
			continue
		}
		if !all && e.needsLoad(ref) && !hasRef(t.Loaded, ref) {
			continue
		}
		if isChildTool(name) && t.InstanceID == "" || name == "agent_spawn" && (t.Depth >= e.cfg.MaxDepth || t.InstanceID == "" && len(run.Plans) > 0) {
			continue
		}
		if mode == core.ReadOnly && (WriteTool(name) || name == "job_stop") {
			continue
		}
		if name == "read_image" {
			v, ok := m.(interface{ SupportsVision() bool })
			if !ok || !v.SupportsVision() {
				continue
			}
		}
		if e.worktrees != nil && t.Workspace.ID == "" && (name == "exec_command" || strings.HasPrefix(name, "job_")) {
			// A shell rooted above the pool would cover every child checkout.
			continue
		}
		if (name == "exec_command" || name == "job_input") && !e.commandsAvailable(mode) {
			continue
		}
		if strings.HasPrefix(name, "job_") && e.cfg.Runner == nil || strings.HasPrefix(name, "skill_") && e.cfg.Extensions == nil {
			continue
		}
		if _, ok := core.BuiltinTool(name); ok && !core.ManagedTool(name) && e.cfg.Root == "" && e.cfg.Runner == nil {
			continue
		}
		d, err := lookup.definition(ctx, e, t, ref)
		if err != nil {
			if isMCP(ref) && (errors.Is(err, core.ErrDenied) || errors.Is(err, core.ErrUnsupported) || errors.Is(err, core.ErrNotFound)) {
				continue
			}
			return nil, err
		}
		d.Schema = slices.Clone(d.Schema)
		if (name == "read_file" || name == "read_image") && mode == core.WorkspaceWrite && t.InstanceID == "" && t.Workspace == (core.WorkspaceRef{}) {
			if _, ok := e.cfg.Runner.(*local.Runner); ok {
				d.Description += " To request a single file outside the workspace, use its absolute path with justification. A separate user decision may be required. Never use a shell to bypass a denied read."
			}
		}
		if name == "exec_command" {
			d = core.CommandToolForRunner(d, mode, e.cfg.Runner)
		}
		if name == "agent_spawn" {
			x, er := read[sessionRow](ctx, e, "sessions", t.SessionID)
			if er != nil {
				return nil, er
			}
			effective, offered, expandErr := effectiveAgentSpawnDefinition(d, x)
			if expandErr != nil {
				return nil, expandErr
			}
			if !offered {
				continue
			}
			d = effective
		}
		out = append(out, core.ModelTool(d))
	}
	return out, nil
}

// effectiveAgentSpawnDefinition returns the agent_spawn definition exposed to
// the model for the session's current roles: the static schema with its role
// property enumerated from the session, and the static description followed
// by one "name: When" line per role. It reports offered=false when the
// session has no roles; available() then omits the tool and evidence builders
// must not invent an enum. The input definition is never modified in place.
func effectiveAgentSpawnDefinition(def core.ToolDef, session sessionRow) (core.ToolDef, bool, error) {
	if def.Ref.Name != "agent_spawn" {
		return def, true, nil
	}
	names := roleNames(session.Roles)
	if len(names) == 0 {
		return def, false, nil
	}
	var schema map[string]any
	if err := json.Unmarshal(def.Schema, &schema); err != nil {
		return core.ToolDef{}, false, err
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return core.ToolDef{}, false, fmt.Errorf("agent_spawn definition has no object properties")
	}
	roleProp, ok := properties["role"].(map[string]any)
	if !ok {
		return core.ToolDef{}, false, fmt.Errorf("agent_spawn definition has no role property")
	}
	roleProp["enum"] = names
	out := def
	out.Schema = raw(schema)
	for _, name := range names {
		out.Description += "\n" + name + ": " + session.Roles[name].When
	}
	return out, true, nil
}

func (s toolsService) catalog(ctx context.Context, id string, all bool) ([]core.ToolDef, error) {
	t, err := read[taskRow](ctx, s.Engine, "tasks", id)
	if err != nil {
		return nil, err
	}
	m, err := s.resolveModel(ctx, t.ModelID)
	if err != nil {
		return nil, err
	}
	return s.available(ctx, t, all, m)
}

func (s toolsService) List(ctx context.Context, id string) ([]core.ToolDef, error) {
	return s.catalog(ctx, id, false)
}

func (s toolsService) Search(ctx context.Context, id, q string) ([]core.ToolDef, error) {
	if err := s.discoverSelected(ctx, id); err != nil {
		return nil, err
	}
	defs, err := s.catalog(ctx, id, true)
	if err != nil {
		return nil, err
	}
	q = strings.ToLower(q)
	var matches []core.ToolDef
	for _, d := range defs {
		if strings.Contains(strings.ToLower(d.Ref.Name+" "+d.Description), q) {
			matches = append(matches, d)
		}
	}
	return matches, nil
}

func (s toolsService) Load(ctx context.Context, id string, ref core.ToolRef, opts ...Option) (Receipt, error) {
	defs, err := s.catalog(ctx, id, true)
	if err != nil {
		return Receipt{}, err
	}
	if !slices.ContainsFunc(defs, func(d core.ToolDef) bool { return d.Ref == ref }) {
		return Receipt{}, core.ErrDenied
	}
	return mutate(ctx, s.Engine, "tool.load", []any{id, ref}, opts, func(tx Transaction, o Option) (Receipt, error) {
		t, err := get[taskRow](tx, "tasks", id)
		if err != nil {
			return Receipt{}, err
		}
		if terminal(t.State) || !hasRef(t.Tools, ref) {
			return Receipt{}, core.ErrDenied
		}
		if !hasRef(t.Loaded, ref) {
			t.Loaded = append(t.Loaded, ref)
			t.Version++
		}
		return receipt(id, "Loaded", t.Version), put(tx, "tasks", id, t)
	})
}

func (s toolsService) Result(ctx context.Context, id string) (core.ToolResult, error) {
	c, err := read[callRow](ctx, s.Engine, "tool_calls", id)
	if isTodo(c.Call.Tool.Name) && ctx.Value(childIdentity{}) != nil {
		return core.ToolResult{}, core.ErrDenied
	}
	if err == nil {
		s.observeApproval(s.ctx, c.Result)
	}
	return c.Result, err
}

func (s toolsService) Call(ctx context.Context, id string, call core.ToolCall, opts ...Option) (core.ToolResult, error) {
	if isTodo(call.Tool.Name) && ctx.Value(childIdentity{}) != nil {
		return core.ToolResult{}, core.ErrDenied
	}
	t, err := read[taskRow](ctx, s.Engine, "tasks", id)
	if err != nil {
		return core.ToolResult{}, err
	}
	if s.blockedSessions[t.SessionID] {
		return core.ToolResult{}, ErrHistoryOnly
	}
	if _, registered := s.defs[call.Tool]; !registered && !isMCP(call.Tool) {
		return core.ToolResult{}, core.ErrDenied
	}
	call.Args = slices.Clone(call.Args)
	if len(call.Args) == 0 {
		call.Args = raw(struct{}{})
	}
	if s.needsLoad(call.Tool) && !hasRef(t.Loaded, call.Tool) {
		return core.ToolResult{}, core.ErrDenied
	}
	if call.Tool.Name == "read_image" {
		m, err := s.resolveModel(ctx, t.ModelID)
		if err != nil {
			return core.ToolResult{}, err
		}
		v, ok := m.(interface{ SupportsVision() bool })
		if !ok || !v.SupportsVision() {
			return core.ToolResult{}, core.ErrDenied
		}
	}
	if (strings.HasPrefix(call.Tool.Name, "skill_") && s.cfg.Extensions == nil) || (strings.HasPrefix(call.Tool.Name, "job_") && s.cfg.Runner == nil) {
		return core.ToolResult{}, core.ErrUnsupported
	}
	call.Args, err = s.bindDefaultShell(ctx, t, call)
	if err != nil {
		return core.ToolResult{}, err
	}
	if core.LocalFileRunner(s.cfg.Runner) && s.handlers[call.Tool] == nil {
		// Keep external reads intact for the single-file broker. Authorization
		// checks the original arguments on any normalization failure.
		call, _ = core.NormalizeLocalFileCall(t.root(s.cfg.Root), call)
	}
	var check toolCheck
	decision, err := s.checkBoundTool(ctx, t, call, &check, s.cfg.Policy)
	if err != nil {
		return core.ToolResult{}, err
	}
	binding := check.binding
	if decision.Verdict == core.VerdictReview {
		return s.reviewCall(ctx, t, call, check, opts...)
	}
	checkedModel := t.ModelID
	var start bool
	cid, err := mutate(ctx, s.Engine, "tool.call", []any{id, call}, opts, func(tx Transaction, o Option) (string, error) {
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return "", err
		}
		t, err := get[taskRow](tx, "tasks", id)
		if err != nil {
			return "", err
		}
		if terminal(t.State) || t.Cancel || r.State != "Running" || staleInstruction(ctx, t) {
			return "", core.ErrDenied
		}
		if !hasRef(t.Tools, call.Tool) || s.needsLoad(call.Tool) && !hasRef(t.Loaded, call.Tool) {
			decision = core.Decision{Verdict: "deny", Reason: "tool not available to this task"}
		}
		if call.Tool.Name == "agent_spawn" && (t.Depth >= s.cfg.MaxDepth || t.InstanceID == "" && len(r.Plans) > 0) || isChildTool(call.Tool.Name) && t.InstanceID == "" {
			return "", core.ErrDenied
		}
		if err = checkLease(tx, t); err != nil {
			return "", err
		}
		row := callRow{InstructionVersion: t.InstructionVersion, Workspace: t.Workspace, TaskID: id, RunID: r.ID, Call: call, Root: t.root(s.cfg.Root), Result: core.ToolResult{CallID: uid(), State: "Running"}}
		row.Result.ActionID = row.Result.CallID
		row.ParallelGroup = parallelGroup(ctx, call)
		current, err := s.toolAuthorization(tx, t)
		if err != nil {
			return "", err
		}
		if decision.Verdict != "deny" && check.authorization != current {
			return "", core.ErrDenied
		}
		row.PolicyID, row.PolicyRevision = current.policyID, current.policyRevision
		row.AutomaticRead = check.automaticRead
		row.Effect = effectful(call)
		if binding.File.Path != "" && decision.Verdict != "deny" {
			row.CommandBinding = binding
		}
		if commandTool(call) && decision.Verdict != "deny" {
			row.CommandBinding = binding
			row.WorkspaceEscalation = binding.Preflight.Verdict == "ask" && decision.Verdict == "ask"
		}
		if f, er := get[executionFrame](tx, "frames", id); er == nil && f.Pending != nil {
			for i, proposed := range f.Pending.Calls {
				if o.key == f.TurnID+"/"+proposed.CallID && proposed.Tool == call.Tool {
					row.ModelCallID, row.TurnID, row.Ordinal = proposed.CallID, f.TurnID, i+1
					break
				}
			}
		} else if er != nil && !errors.Is(er, core.ErrNotFound) {
			return "", er
		}
		if row.TurnID == "" {
			row.RequestRef = o.key
		}
		var approval *approvalRow
		switch decision.Verdict {
		case "allow":
			// A checklist has no external dispatch. Commit its result and
			// original call key with the one inline event, so a replay cannot
			// mutate again or trigger a tool.running/finished refresh.
			if isTodo(call.Tool.Name) {
				if t.ModelID != checkedModel {
					return "", core.ErrDenied
				}
				data, err := applyTodo(tx, t, &r, call)
				if err != nil && !(errors.Is(err, core.ErrConflict) && data != nil) {
					return "", err
				}
				row.Result.State, row.Result.Data = "Succeeded", data
				if err != nil {
					row.Result.State = "Failed"
					row.Result.Failure = &core.Failure{Code: "conflict", Reason: "Checklist version changed."}
				}
				return row.Result.CallID, s.settleTool(tx, &row, "executor")
			}
			start = true
		case "ask":
			ap := makeApproval(t, row, decision)
			row.Result.State = "Pending"
			row.Result.ApprovalID = ap.ID
			approval = &ap
			r.ApprovalID = ap.ID
			if r.QuestionID == "" {
				r.WaitReason = "approval"
			}
			r.Version++
		default:
			row.Result.State = "Denied"
			row.Result.Failure = &core.Failure{Code: "denied", Reason: decision.Reason, ReasonCode: denialReason(decision.Reason)}
		}
		if commandTool(call) && decision.Verdict != "deny" {
			if err = s.checkCommandBinding(tx, t, row); err != nil {
				return "", err
			}
		}
		prepareEffect(&row)
		if err = put(tx, "tool_calls", row.Result.CallID, row); err != nil {
			return "", err
		}
		if approval != nil {
			if err = put(tx, "approvals", approval.ID, *approval); err != nil {
				return "", err
			}
		}
		return row.Result.CallID, emit(tx, &r, Event{Kind: "tool." + strings.ToLower(row.Result.State), TaskID: id, InstanceID: t.InstanceID, ApprovalID: row.Result.ApprovalID, Data: raw(row.Result.CallID)})
	})
	if err != nil {
		return core.ToolResult{}, err
	}
	if start {
		return s.invoke(ctx, cid, false)
	}
	return s.Result(ctx, cid)
}

func callBaseline(c core.ToolCall) string {
	var in struct {
		Baseline        string
		ExpectedVersion string `json:"expected_version"`
		Baselines       map[string]string
	}
	_ = decode(c.Args, &in)
	if len(in.Baselines) > 0 {
		return string(raw(in.Baselines))
	}
	if c.Baseline != "" {
		return c.Baseline
	}
	if in.Baseline != "" {
		return in.Baseline
	}
	return in.ExpectedVersion
}

func makeApproval(t taskRow, c callRow, d core.Decision) approvalRow {
	var in struct {
		Path, From, To, Content, Patch string
		PatchRef                       string `json:"patch_ref"`
		Edits                          json.RawMessage
		Baselines                      map[string]string
	}
	_ = decode(c.Call.Args, &in)
	ap := Approval{ID: uid(), TaskID: t.ID, CallID: c.Result.CallID, Applicant: t.InstanceID, Purpose: c.Call.Tool.Name, TargetHash: effectTarget(c), Baseline: c.Call.Baseline, Version: 1, ExpiresAt: approvalDeadline(c.Call), Risk: d.Reason}
	if f := c.CommandBinding.File; f.Path != "" {
		in.Path = f.Path
		ap.ExternalRead = !f.Trusted && c.CommandBinding.FileGrant == ""
		ap.Arguments = string(c.Call.Args)
	}
	if c.ReviewID != "" || commandTool(c.Call) || c.Workspace.ID != "" || ap.ExternalRead {
		ap.Root, ap.NodeID = c.Root, nodeFor(t)
		if ap.Applicant == "" {
			ap.Applicant = t.ID
		}
	}
	if c.ReviewID != "" {
		ap.ReviewID = c.ReviewID
		ap.Arguments = string(c.Call.Args)
	}
	if commandTool(c.Call) {
		// Keep argument boundaries, the interpreter and execution options visible.
		ap.Command = string(c.Call.Args)
		ap.WorkspaceEscalation = c.WorkspaceEscalation
		if c.WorkspaceEscalation {
			reason := strings.TrimSpace(c.CommandBinding.Preflight.Reason)
			if reason == "" {
				reason = "执行器要求在文件沙箱外运行此命令。"
			}
			ap.Risk = "单次命令获得该用户全部文件权限。本次执行将脱离文件沙箱。原因：" + reason
			if d.Reason != "" && d.Reason != c.CommandBinding.Preflight.Reason {
				ap.Risk += "\n" + d.Reason
			}
		}
	}
	ap.Diff = in.Content + in.Patch
	if in.Edits != nil {
		ap.Diff = string(in.Edits)
	}
	if in.PatchRef != "" {
		ap.Diff = "artifact " + in.PatchRef
	}
	for path := range in.Baselines {
		ap.Paths = append(ap.Paths, path)
	}
	slices.Sort(ap.Paths)
	for _, p := range []string{in.Path, in.From, in.To} {
		if p != "" {
			ap.Paths = append(ap.Paths, p)
		}
	}
	ap.Baseline = callBaseline(c.Call)
	return approvalRow{Approval: ap, RunID: t.RunID, Scope: t.Scope, State: "Pending", PolicyID: c.PolicyID}
}

// ChildSendError rejects a message with the verified child state and a public
// reason code. Its Error text is safe to persist and never includes raw host
// errors, credentials, request bodies or model prompts.
type ChildSendError struct {
	State  string
	Reason string
}

func (e *ChildSendError) Error() string {
	return "child message not accepted (state=" + e.State + ", reason=" + e.Reason + ")"
}

func (e *ChildSendError) Unwrap() error { return core.ErrConflict }

// publicChildReasonCode bounds ChildSendError codes to App-authored categories.
func publicChildReasonCode(code string) string {
	switch code {
	case "model_disabled", "model_missing", "model_auth", "model_rate_limit", "model_connection",
		"context_exceeded", "budget_exceeded", "step_limit", "user_stopped", "parent_stopped", "child_terminal", "child_not_running":
		return code
	}
	return ""
}

func providerHTTPMatch(msg, code string) bool {
	for _, prefix := range []string{"model provider HTTP ", "provider HTTP ", "gateway HTTP "} {
		rest, ok := strings.CutPrefix(msg, prefix)
		if !ok || !strings.HasPrefix(rest, code) {
			continue
		}
		tail := rest[len(code):]
		if tail == "" || strings.HasPrefix(tail, ":") || strings.HasPrefix(tail, " ") {
			return true
		}
	}
	return false
}

// publicReasonNext gives the parent model a safe next step for a public code.
func publicReasonNext(code string) string {
	switch code {
	case "model_disabled":
		return "The bound model is disabled. Do not retry in a loop or switch models silently; ask the user to enable it or choose another configured role."
	case "model_missing":
		return "The bound model configuration is missing. Do not retry in a loop or substitute the parent model; ask the user to configure the role model."
	case "model_auth":
		return "Model authentication failed. Do not repeat the request; ask the user to check provider credentials and authorization."
	case "model_rate_limit":
		return "Model requests are rate or quota limited. Avoid tight retry loops; continue independent work or report the limitation."
	case "model_connection":
		return "Could not connect to the model service. Continue independent work if possible before considering another attempt."
	case "context_exceeded":
		return "The child exceeded the model context limit. Narrow its goal or split the work into smaller delegations before spawning again."
	case "budget_exceeded":
		return "The task budget limit was reached. Do not respawn without reviewing the budget limits with the user."
	case "step_limit":
		return "The child reached its maximum model steps. Review its progress and narrow any remaining work."
	case "user_stopped":
		return "Stopped by the user. Do not send further messages to this instance. Start new work only on an explicit user request."
	case "parent_stopped":
		return "Stopped because the parent or main task stopped. Do not restart it independently."
	case "child_terminal":
		return "The child has finished and cannot accept messages. Use its delivered report; spawn a new instance for new work."
	case "child_not_running":
		return "The child cannot accept messages. Check agent_list for the current state."
	case "limit":
		return "The child reached a task limit. Review its progress and the applicable limits."
	}
	return ""
}

// Only return stable error categories to models, including parent models
// consuming failed child reports. Wrapped errors may contain host secrets.
func publicError(err error) string {
	if err == nil {
		return "operation_failed"
	}
	var sendErr *ChildSendError
	if errors.As(err, &sendErr) {
		if code := publicChildReasonCode(sendErr.Reason); code != "" {
			return code
		}
		return "conflict"
	}
	for _, entry := range []struct {
		err  error
		code string
	}{
		{ErrModelDisabled, "model_disabled"}, {ErrModelMissing, "model_missing"},
		{core.ErrContextOverflow, "context_exceeded"},
		{core.ErrOutcomeUnknown, "unknown"}, {errUnknown, "unknown"},
		{local.ErrExecutableNotFound, "executable_not_found"}, {local.ErrShellNotFound, "shell_not_found"},
		{local.ErrSandboxAccessDenied, "sandbox_access_denied"}, {core.ErrSandboxUnavailable, "sandbox_unavailable"},
		{core.ErrQueueTimeout, "queue_timeout"}, {core.ErrCheckpointTimeout, "checkpoint_timeout"},
		{local.ErrCheckpointFailed, "checkpoint_failed"}, {local.ErrProcessStart, "process_start_failed"},
		{core.ErrDenied, "denied"}, {core.ErrConflict, "conflict"}, {core.ErrNotFound, "not_found"},
		{core.ErrInvalid, "invalid"}, {core.ErrBusy, "busy"}, {core.ErrUnsupported, "unsupported"},
		{errModelStepLimit, "step_limit"}, {core.ErrBudgetExceeded, "budget_exceeded"}, {core.ErrLimit, "limit"},
		{context.Canceled, "cancelled"}, {context.DeadlineExceeded, "timeout"},
	} {
		if errors.Is(err, entry.err) {
			return entry.code
		}
	}
	msg := err.Error()
	// Frames persist Failure strings, which can lose errors.Is identity.
	for _, entry := range []struct{ text, code string }{
		{ErrModelDisabled.Error(), "model_disabled"}, {ErrModelMissing.Error(), "model_missing"},
		{core.ErrContextOverflow.Error(), "context_exceeded"}, {core.ErrBudgetExceeded.Error(), "budget_exceeded"},
		{"model provider returned an error: authentication", "model_auth"},
		{"model provider returned an error: permission", "model_auth"},
		{"model provider returned an error: rate_limit", "model_rate_limit"},
		{"model provider returned an error: quota", "model_rate_limit"},
		{"model provider returned an error: context_length", "context_exceeded"},
		{"model provider returned an error: model_not_found", "model_missing"},
		{"chatgpt: subscription_sharing_invalid_user", "model_auth"},
		{"chatgpt: chatpass_v2_invalid_authorization_context", "model_auth"},
		{"chatgpt: chatpass_v2_scope_not_authorized", "model_auth"},
		{"chatgpt: subscription_sharing_usage_limit_exceeded", "model_rate_limit"},
	} {
		if msg == entry.text {
			return entry.code
		}
	}
	for _, pair := range []struct{ code, out string }{
		{"401", "model_auth"}, {"403", "model_auth"}, {"429", "model_rate_limit"},
	} {
		if providerHTTPMatch(msg, pair.code) {
			return pair.out
		}
	}
	// Transport errors carry raw network detail; classify by fixed prefix only.
	if strings.HasPrefix(msg, "model transport:") || msg == "gateway transport failed" {
		return "model_connection"
	}
	return "operation_failed"
}

func (e *Engine) invoke(ctx context.Context, id string, approved bool) (core.ToolResult, error) {
	if cerr := ctx.Err(); cerr != nil {
		return core.ToolResult{}, cerr
	}
	row, err := read[callRow](e.ctx, e, "tool_calls", id)
	if err != nil {
		return core.ToolResult{}, err
	}
	t, err := read[taskRow](e.ctx, e, "tasks", row.TaskID)
	if err != nil {
		return core.ToolResult{}, err
	}
	ctx = withInstruction(ctx, row.InstructionVersion)
	// Approval can resume an already persisted call outside processCalls.
	// Never honor an old unguarded model move through the host-only path.
	if row.ModelCallID != "" && row.Call.Tool.Name == "move_path" {
		def, ok := core.BuiltinTool("move_path")
		if !ok || row.Call.Baseline == "" || row.Call.Baseline == "absent" || core.ValidateToolArgs(core.ModelTool(def), row.Call.Args) != nil {
			err = core.ErrDenied
		}
	}
	if err != nil || row.ReviewID == "" && (t.Cancel || staleInstruction(ctx, t)) {
		err = core.ErrDenied
	} else if approved {
		var d core.Decision
		var check toolCheck
		policy := e.cfg.Policy
		if row.ReviewID != "" {
			// beginDispatch checks host policy for an already reviewed call.
			policy = nil
		}
		d, err = e.checkBoundTool(ctx, t, row.Call, &check, policy)
		fresh := check.binding
		if err == nil && commandTool(row.Call) && (fresh != row.CommandBinding || row.WorkspaceEscalation && d.Verdict != "ask") {
			err = core.ErrDenied
		}
		if err == nil && row.CommandBinding.File.Path != "" && (fresh.File != row.CommandBinding.File || fresh.SessionID != t.SessionID) {
			err = core.ErrConflict
		}
		if err == nil && (d.Verdict == "deny" || check.automaticRead != row.AutomaticRead) {
			err = core.ErrDenied
		}
		// A host ask precedes any required AI review. A reviewer ask
		// already has a ReviewID and must not trigger a second review.
		if err == nil && row.ReviewID == "" && check.review {
			switch rerr := e.reviewApprovedCall(ctx, &row, t, check.authorization); {
			case rerr == nil:
			case errors.Is(rerr, errApprovalReviewFailed):
				return e.callResult(ctx, row.Result.CallID)
			case errors.Is(rerr, context.Canceled) || errors.Is(rerr, context.DeadlineExceeded):
				return core.ToolResult{}, rerr
			default:
				err = rerr
			}
		}
	}
	if err == nil && row.ReviewID == "" && (row.Root != t.root(e.cfg.Root) || row.Workspace != t.Workspace) {
		err = core.ErrDenied
	}
	if ctx.Err() != nil {
		return core.ToolResult{}, ctx.Err()
	}
	var out json.RawMessage
	if err == nil {
		// beginDispatch checks the live run and task together. Reviewed calls
		// also record why a state or authorization change blocked dispatch.
		if err = e.beginDispatch(ctx, row); err != nil {
			if ctx.Err() != nil {
				return core.ToolResult{}, ctx.Err()
			}
			if errors.Is(err, errApprovalReviewFailed) {
				return e.callResult(ctx, row.Result.CallID)
			}
		} else if row.Call.Tool.Name == "ask_user" {
			if err = e.requestInput(ctx, t, &row); err == nil {
				return row.Result, nil
			}
		} else {
			if row.Call.Tool.Name == "result_read" && row.ModelCallID != "" {
				ctx = context.WithValue(ctx, modelResultRead{}, true)
			}
			if approved {
				out, err = e.routeApproved(ctx, t, row)
			} else {
				out, err = e.route(ctx, t, row)
			}
		}
	}
	result := row.Result
	if err != nil && row.Call.Tool.Name == "exec_command" {
		row.Diagnostic = diagnoseCommand(err)
	}
	if err == nil && len(out) > core.MaxToolBytes {
		err = core.ErrLimit
	}
	var sendErr *ChildSendError
	switch {
	case err == nil && json.Valid(out):
		result.State = "Succeeded"
		result.Data = out
	case errors.Is(err, core.ErrOutcomeUnknown), errors.Is(err, errUnknown):
		// Joined rollback failures may also contain conflict or denial.
		// A lost outcome must not be converted into a retryable diagnostic.
		result.State = "Unknown"
		result.Failure = &core.Failure{Code: "unknown", Reason: errUnknown.Error()}
	case errors.Is(err, ErrModelDisabled), errors.Is(err, ErrModelMissing):
		result.State = "Failed"
		code := publicError(err)
		result.Failure = &core.Failure{Code: code, Reason: publicReasonNext(code)}
	case errors.As(err, &sendErr):
		code := publicError(err)
		result.State = "Failed"
		result.Failure = &core.Failure{Code: code, Reason: sendErr.Error()}
		result.Data = raw(map[string]string{"error": code, "reason": sendErr.Reason, "state": sendErr.State, "next": publicReasonNext(code)})
	case errors.Is(err, core.ErrDenied):
		result.State = "Denied"
		result.Failure = &core.Failure{Code: "denied", Reason: err.Error()}
	default:
		if err == nil {
			err = fmt.Errorf("%w: tool output is not JSON", core.ErrInvalid)
		}
		result.State = "Failed"
		if errors.Is(err, errUnknown) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			result.State = "Unknown"
		}
		result.Failure = &core.Failure{Code: publicError(err), Reason: err.Error()}
	}
	if result.Failure != nil && result.State != "Unknown" {
		result.Failure.ReasonCode = executionReason(err, row.Diagnostic)
	}
	if row.Call.Tool.Name == "todo_write" && errors.Is(err, core.ErrConflict) {
		result.Data = out
	}
	if row.ModelCallID != "" && (result.State == "Failed" || result.State == "Denied") {
		call := core.ProposedCall{CallID: row.ModelCallID, Tool: row.Call.Tool, Args: row.Call.Args}
		if issue, ok := core.FileToolFeedback(call, err); ok {
			// Keep the raw reason host-only. Persist the safe diagnostic so
			// recovery can report the same edit number and candidate lines.
			result.Data = issue.Data
			var file struct{ Error string }
			if json.Unmarshal(issue.Data, &file) == nil && publicToolReason(file.Error) {
				result.Failure.ReasonCode = file.Error
			}
		}
	}
	err = e.update(e.ctx, func(tx Transaction) error {
		row.Result = result
		if er := storeFilePermission(tx, t, row); er != nil {
			return er
		}
		if er := e.settleTool(tx, &row, "executor"); er != nil {
			return er
		}
		// A fast job may already have advanced the launch run's cursor.
		r, er := get[runRow](tx, "runs", t.RunID)
		if er != nil {
			return er
		}
		result = row.Result
		return emit(tx, &r, Event{Kind: "tool.finished", TaskID: t.ID, InstanceID: t.InstanceID, Data: raw(id)})
	})
	if err != nil {
		// The side effect may already have happened. Do not translate failure
		// to persist its receipt into a tool error that a model could retry.
		result.State = "Unknown"
		result.Data = nil
		result.Failure = &core.Failure{Code: "lost_receipt", Reason: err.Error()}
		retryErr := e.update(e.ctx, func(tx Transaction) error {
			row.Result = result
			if er := recordEffectResult(tx, &row, "recovery"); er != nil {
				return er
			}
			return put(tx, "tool_calls", id, row)
		})
		if retryErr != nil && e.ctx.Err() == nil {
			e.failStore(retryErr)
		}
		return result, fmt.Errorf("%w: %v", errUnknown, err)
	}
	e.watchJob(row)
	return result, nil
}

func closeApprovals(tx Transaction, runID, taskID string) error {
	return visitRows(tx, "approvals", func(id string, ap approvalRow) error {
		if ap.RunID != runID || taskID != "" && ap.TaskID != taskID || ap.State != "Pending" {
			return nil
		}
		c, err := get[callRow](tx, "tool_calls", ap.CallID)
		if err != nil {
			return err
		}
		ap.State = "Cancelled"
		ap.ResolvedAt = now()
		ap.Version++
		c.Result.State = "Cancelled"
		c.Result.Failure = &core.Failure{Code: "cancelled", Reason: "task ended before approval"}
		if err = put(tx, "tool_calls", ap.CallID, c); err != nil {
			return err
		}
		return put(tx, "approvals", id, ap)
	})
}

func refreshApproval(tx Transaction, r *runRow) error {
	r.ApprovalID = ""
	if r.WaitReason == "approval" {
		r.WaitReason = ""
	}
	xs, err := rows[approvalRow](tx, "approvals")
	if err != nil {
		return err
	}
	for _, x := range xs {
		if x.RunID == r.ID && x.State == "Pending" {
			r.ApprovalID = x.ID
			if r.QuestionID == "" {
				r.WaitReason = "approval"
			}
			break
		}
	}
	return nil
}

func (a approvalsService) Pending(ctx context.Context, scope string) ([]Approval, error) {
	aps, err := list[approvalRow](ctx, a.Engine, "approvals")
	if err != nil {
		return nil, err
	}
	var out []Approval
	for _, x := range aps {
		if x.State == "Pending" && (scope == "" || x.Scope == scope) {
			out = append(out, x.Approval)
		}
	}
	return out, nil
}

func (a approvalsService) Get(ctx context.Context, id string) (Approval, error) {
	x, err := read[approvalRow](ctx, a.Engine, "approvals", id)
	return x.Approval, err
}

func (a approvalsService) Resolve(ctx context.Context, in Resolution, opts ...Option) (Receipt, error) {
	if in.Choice != core.Deny && in.Choice != core.AllowOnce && in.Choice != core.AllowSessionRead {
		return Receipt{}, core.ErrInvalid
	}
	if ctx.Value(childIdentity{}) != nil {
		return Receipt{}, core.ErrDenied
	}
	var start bool
	rec, err := mutate(ctx, a.Engine, "approval.resolve", in, opts, func(tx Transaction, o Option) (Receipt, error) {
		ap, err := get[approvalRow](tx, "approvals", in.ApprovalID)
		if err != nil {
			return Receipt{}, err
		}
		if ap.State == "Expired" {
			return Receipt{}, ErrApprovalExpired
		}
		if err = requireVersion(o, ap.Version); err != nil {
			return Receipt{}, err
		}
		if ap.State != "Pending" {
			return Receipt{}, core.ErrConflict
		}
		r, err := get[runRow](tx, "runs", ap.RunID)
		if err != nil {
			return Receipt{}, err
		}
		if a.blockedSessions[r.SessionID] {
			return Receipt{}, ErrHistoryOnly
		}
		row, err := get[callRow](tx, "tool_calls", ap.CallID)
		if err != nil {
			return Receipt{}, err
		}
		task, err := get[taskRow](tx, "tasks", row.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		if terminal(r.State) || r.State == "CancelRequested" || task.Cancel || task.InstructionVersion != row.InstructionVersion ||
			row.Result.State != "Pending" || ap.TargetHash != effectTarget(row) || row.Root != task.root(a.cfg.Root) || row.Workspace != task.Workspace ||
			ap.ID != in.ApprovalID || row.Result.ApprovalID != ap.ID || row.Result.CallID != ap.CallID || row.TaskID != ap.TaskID || row.RunID != ap.RunID || row.ReviewID != ap.ReviewID {
			return Receipt{}, core.ErrConflict
		}
		if ap.Expired(now()) {
			return a.expireApproval(tx, ap)
		}
		if in.Choice == core.AllowSessionRead {
			if !ap.ExternalRead || row.CommandBinding.File.Path == "" || row.CommandBinding.File.Trusted ||
				row.CommandBinding.SessionID != task.SessionID || task.ParentID != "" || task.InstanceID != "" ||
				(row.Call.Tool.Name != "read_file" && row.Call.Tool.Name != "read_image") {
				return Receipt{}, core.ErrDenied
			}
			row.RememberFile = true
		}
		ap.Version++
		ap.State = "Denied"
		ap.ResolutionKey, ap.DecisionReason, ap.ResolvedAt = o.key, in.Reason, now()
		row.Result.State = "Denied"
		row.Result.Failure = &core.Failure{Code: "denied", Reason: in.Reason, ReasonCode: "approval_denied"}
		if in.Choice == core.AllowOnce || in.Choice == core.AllowSessionRead {
			if commandTool(row.Call) {
				if !row.matchesCommandApproval(ap) || ap.ID != in.ApprovalID {
					return Receipt{}, core.ErrDenied
				}
				if er := a.checkCommandBinding(tx, task, row); er != nil {
					return Receipt{}, er
				}
			}
			mode, er := a.attemptMode(tx, task)
			if er != nil {
				return Receipt{}, er
			}
			if ap.ReviewID != "" && (!task.requiresReview(mode) || task.Cancel || terminal(task.State) || ap.Scope != task.Scope ||
				ap.Root != row.Root || ap.Purpose != row.Call.Tool.Name || string(raw(json.RawMessage(ap.Arguments))) != string(raw(row.Call.Args))) {
				return Receipt{}, core.ErrDenied
			}
			if mode == core.ReadOnly && (WriteTool(row.Call.Tool.Name) || row.Call.Tool.Name == "job_stop") {
				return Receipt{}, core.ErrDenied
			}
			policy, revision, er := scopePolicy(tx, ap.Scope)
			if er != nil {
				return Receipt{}, er
			}
			if row.PolicyID != policy || row.PolicyRevision != revision {
				return Receipt{}, core.ErrDenied
			}
			row.GrantID = grantKey(ap.ID)
			if ap.ReviewID == "" && task.requiresReview(mode) {
				row.HostConfirmation = true
			}
			ap.State = "Approved"
			row.Result.State = "Running"
			row.Result.Failure = nil
			// A synthetic host delegation has more options than the public tool.
			// Never reinterpret those arguments through the model tool handler.
			start = !row.HostSpawn
			prepareEffect(&row)
		}
		if err = put(tx, "tool_calls", ap.CallID, row); err != nil {
			return Receipt{}, err
		}
		if err = put(tx, "approvals", ap.ID, ap); err != nil {
			return Receipt{}, err
		}
		if in.Choice == core.AllowOnce || in.Choice == core.AllowSessionRead {
			if err = issueGrant(tx, ap, row); err != nil {
				return Receipt{}, err
			}
		}
		if r.ApprovalID == ap.ID {
			if err = refreshApproval(tx, &r); err != nil {
				return Receipt{}, err
			}
		}
		r.Version++
		return Receipt{ID: ap.ID, State: ap.State, Version: ap.Version, CallID: ap.CallID, ActionID: row.Result.ActionID}, emit(tx, &r, Event{Kind: "approval.resolved", ApprovalID: ap.ID, TaskID: ap.TaskID})
	})
	if err == nil && rec.State == "Expired" {
		return rec, ErrApprovalExpired
	}
	if err == nil && start {
		_, err = a.invoke(ctx, rec.CallID, true)
	}
	return rec, err
}

func (a actionsService) Reconcile(ctx context.Context, id string) (Receipt, error) {
	row, err := read[callRow](ctx, a.Engine, "tool_calls", id)
	if err != nil {
		return Receipt{}, err
	}
	return a.Engine.reconcileEffect(ctx, row)
}
