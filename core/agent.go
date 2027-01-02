package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Agent is an in-memory loop. Each Run has its own history and loaded tools.
type Agent struct {
	cfg       AgentConfig
	defs      []ToolDef
	handlers  map[ToolRef]Handler
	workspace os.FileInfo
}

// SupportsTools honors an explicit capability declaration. A plain
// LanguageModel can receive tools unless its host opts out.
func SupportsTools(m LanguageModel) bool {
	if v, ok := m.(interface{ SupportsTools() bool }); ok {
		return v.SupportsTools()
	}
	if v, ok := m.(interface{ Capabilities() []string }); ok {
		return slices.Contains(v.Capabilities(), "tools")
	}
	return m != nil
}

func NewAgent(cfg AgentConfig) (*Agent, error) {
	if cfg.Model == nil || cfg.MaxSteps < 0 || cfg.ContextWindow < 0 {
		return nil, ErrInvalid
	}
	switch cfg.Mode {
	case "":
		cfg.Mode = ReadOnly
	case ReadOnly, WorkspaceWrite, AutoApprove, FullAccess:
	default:
		return nil, fmt.Errorf("%w: unknown mode %q", ErrInvalid, cfg.Mode)
	}
	if err := cfg.Toolset.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	defs, handlers := cfg.Tools.Snapshot()
	names := cfg.Toolset.Names()
	if !SupportsTools(cfg.Model) || cfg.Toolset.IsSet() && len(names) == 0 {
		names = nil
		defs = nil
		handlers = nil
	}
	// Model function names must identify exactly one version.
	seen := make(map[string]bool)
	for _, def := range defs {
		if seen[def.Ref.Name] {
			return nil, fmt.Errorf("%w: ambiguous tool %s", ErrConflict, def.Ref.Name)
		}
		seen[def.Ref.Name] = true
	}
	needsRoot := false
	for _, name := range names {
		def, ok := BuiltinTool(name)
		if !ok || ManagedTool(name) && name != "tool_search" {
			return nil, fmt.Errorf("%w: %s requires an engine", ErrUnsupported, name)
		}
		if WriteTool(name) && cfg.Mode == ReadOnly {
			continue
		}
		if name == "read_image" {
			v, ok := cfg.Model.(interface{ SupportsVision() bool })
			if !ok || !v.SupportsVision() {
				continue
			}
		}
		if name == "exec_command" {
			if cfg.Mode == WorkspaceWrite && !SupportsWorkspaceCommands(cfg.Runner) {
				continue
			}
			if cfg.Runner == nil {
				return nil, fmt.Errorf("%w: exec_command needs a runner", ErrUnsupported)
			}
		}
		if name != "tool_search" && cfg.Runner == nil {
			needsRoot = true
		}
		// A standalone runner provides neither an artifact store nor job tracking.
		if name == "apply_patch" || name == "exec_command" {
			var schema map[string]any
			if err := json.Unmarshal(def.Schema, &schema); err != nil {
				return nil, err
			}
			props := schema["properties"].(map[string]any)
			if name == "apply_patch" {
				delete(props, "patch_ref")
				delete(schema, "oneOf")
				schema["required"] = []string{"patch", "baselines"}
			} else {
				delete(schema, "if")
				delete(schema, "then")
				delete(props, "background")
				delete(props, "tty")
				delete(props, "wait_ms")
			}
			def.Schema, _ = json.Marshal(schema)
		}
		def = CommandToolForMode(def, cfg.Mode, cfg.Runner)
		if name == "exec_command" {
			var shell string
			if r, ok := cfg.Runner.(interface{ CommandShell(AccessMode) string }); ok {
				shell = r.CommandShell(cfg.Mode)
			}
			def = CommandToolForShell(def, shell)
		}
		defs = append(defs, def)
	}
	var workspace os.FileInfo
	if needsRoot {
		if cfg.Root == "" {
			return nil, fmt.Errorf("%w: workspace root required", ErrUnsupported)
		}
		root, err := filepath.Abs(cfg.Root)
		if err != nil {
			return nil, err
		}
		cfg.Root = root
		r, err := os.OpenRoot(root)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid workspace: %w", ErrInvalid, err)
		}
		workspace, err = r.Stat(".")
		r.Close()
		if err != nil {
			return nil, fmt.Errorf("%w: invalid workspace: %w", ErrInvalid, err)
		}
	}
	return &Agent{cfg: cfg, defs: defs, handlers: handlers, workspace: workspace}, nil
}

func (a *Agent) Run(ctx context.Context, task string) (Reply, error) {
	result, err := a.RunTurn(ctx, History{}, Message{Text: task})
	return result.Reply, err
}

func (a *Agent) authorizeCall(ctx context.Context, id string, call ToolCall) (ToolContext, error) {
	tc := ToolContext{CallID: id, Root: a.cfg.Root, Mode: a.cfg.Mode, Call: call}
	decision, err := AuthorizeTool(ctx, tc, a.cfg.Runner, a.cfg.Policy)
	if err != nil {
		return ToolContext{}, err
	}
	switch decision.Verdict {
	case "allow":
		return tc, ctx.Err()
	case "ask":
		return ToolContext{}, ErrApprovalRequired
	case VerdictReview:
		return ToolContext{}, ErrReviewRequired
	default:
		return ToolContext{}, ErrDenied
	}
}

func (a *Agent) toolOutput(ctx context.Context, tc ToolContext, c ProposedCall, loaded *[]ToolRef) (ToolOutput, error) {
	data, err := a.execute(ctx, tc, c, loaded)
	if errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ToolOutput{}, err
	}
	if c.Tool.Name == "exec_command" && err != nil {
		if feedback, ok := commandFailureFeedback(a.cfg.Runner, c.CallID, err); ok {
			return feedback, nil
		}
	}
	var receipt commandReceipt
	if c.Tool.Name == "exec_command" && err == nil && json.Unmarshal(data, &receipt) != nil {
		err = ErrInvalid
	}
	// Save a confirmed command before the turn loop observes cancellation.
	if end := ctx.Err(); end != nil && !receipt.terminal() {
		return ToolOutput{}, end
	}
	if err == nil {
		switch {
		case len(data) > MaxToolBytes:
			err = ErrLimit
		case !json.Valid(data):
			err = ErrInvalid
		default:
			return ToolOutput{CallID: c.CallID, Data: bytes.Clone(data), Failed: receipt.failed()}, nil
		}
	}
	if feedback, ok := FileToolFeedback(c, err); ok {
		return feedback, nil
	}
	// Use only fixed diagnostics. A handler may attach credentials or host
	// details to an error, or return private data alongside it.
	var code, reason, next string
	switch {
	case errors.Is(err, ErrDenied):
		code, reason, next = "denied", "Access was denied.", "Stay within the granted permissions."
	case errors.Is(err, ErrInvalid):
		code, reason, next = "invalid", "The tool request or result was invalid.", "Check the tool schema and target state before retrying."
	case errors.Is(err, ErrConflict), errors.Is(err, ErrNotFound):
		code, reason = "not_found", "The target was not found."
		if errors.Is(err, ErrConflict) {
			code, reason = "conflict", "The target state conflicts with this request."
		}
		next = "Check the target identifier and current state before retrying."
		if c.Tool.Name == "exec_command" {
			next = "Check the executable, selected shell and working directory before retrying."
		}
	case errors.Is(err, ErrLimit):
		code, reason, next = "limit", "A tool or result limit was reached.", "Narrow the request or split it into smaller steps."
	case errors.Is(err, ErrBusy):
		code, reason, next = "busy", "The target is busy.", "Wait for the current operation to finish."
	case errors.Is(err, ErrUnsupported):
		code, reason, next = "unsupported", "This operation is unsupported.", "Use a supported tool or execution mode."
	default:
		return ToolOutput{}, err
	}
	return ToolOutput{CallID: c.CallID, Failed: true, Data: raw(map[string]string{
		"error": code, "reason": reason, "next": next,
	})}, nil
}

func (a *Agent) execute(ctx context.Context, tc ToolContext, c ProposedCall, loaded *[]ToolRef) (json.RawMessage, error) {
	if handler := a.handlers[c.Tool]; handler != nil {
		return handler(ctx, tc.Call.Args)
	}
	if c.Tool.Name == "tool_search" {
		var input struct {
			Query  string
			Select *ToolRef
		}
		if err := json.Unmarshal(c.Args, &input); err != nil {
			return nil, ErrInvalid
		}
		if input.Select != nil {
			if !slices.ContainsFunc(a.defs, func(def ToolDef) bool { return def.Ref == *input.Select }) {
				return nil, ErrDenied
			}
			if !slices.Contains(*loaded, *input.Select) {
				*loaded = append(*loaded, *input.Select)
			}
			return json.Marshal(map[string]string{"state": "pending", "effective": "next_request"})
		}
		matches := []ToolDef{}
		for _, def := range a.defs {
			def = ModelTool(def)
			if strings.Contains(strings.ToLower(def.Ref.Name+" "+def.Description), strings.ToLower(input.Query)) {
				matches = append(matches, def)
			}
		}
		return ToolCandidates(matches), nil
	}
	if a.cfg.Runner != nil {
		return RunBuiltin(ctx, a.cfg.Runner, tc, false)
	}
	return RunLocalTool(ctx, tc.Root, a.workspace, tc.Call)
}

func ToolCandidates(defs []ToolDef) json.RawMessage {
	items := make([]map[string]string, 0, len(defs))
	for _, d := range defs {
		items = append(items, map[string]string{"name": d.Ref.Name, "version": d.Ref.Version, "description": d.Description})
	}
	return raw(map[string]any{"candidates": items})
}

// The runner owns the sandbox, process tree and cancellation. Core supplies
// a fallback deadline, rejects unsupported job mode and bounds model data.
func RunBuiltin(ctx context.Context, runner Runner, tc ToolContext, allowBackground bool) (json.RawMessage, error) {
	if runner == nil {
		return nil, ErrUnsupported
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	command := tc.Call.Tool.Name == "exec_command"
	if tc.WorkspaceEscalated {
		if !command || tc.Mode != WorkspaceWrite || strings.TrimSpace(tc.CallID) == "" || strings.TrimSpace(tc.ActionID) == "" {
			return nil, ErrDenied
		}
		// Never convert a slow approved command into a tracked job.
		allowBackground = false
	}
	tc.AllowBackground = allowBackground
	if tc.Call.Tool.Name == "job_input" {
		if err := validateJobInput(tc.Call.Args); err != nil {
			return nil, err
		}
	}
	if command {
		if err := ValidateToolArgs(builtins["exec_command"].def, tc.Call.Args); err != nil {
			return nil, err
		}
	}
	if command || tc.Call.Tool.Name == "job_input" {
		d, err := commandDecision(ctx, tc, runner)
		if err != nil {
			return nil, err
		}
		if d.Verdict == "deny" || (d.Verdict == "ask") != tc.WorkspaceEscalated {
			return nil, ErrDenied
		}
	}
	if command {
		input := commandArgs{Timeout: 30000}
		if err := json.Unmarshal(tc.Call.Args, &input); err != nil {
			return nil, ErrInvalid
		}
		if (input.Background || input.TTY) && !allowBackground {
			return nil, ErrUnsupported
		}
		// A phase-aware runner starts its own timer only once the process
		// exists. A second timeout here would also charge queueing and
		// preparation to timeout_ms and could discard a confirmed receipt.
		if timed, ok := runner.(CommandTimeoutRunner); !ok || !timed.ManagesCommandTimeout() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Duration(input.Timeout)*time.Millisecond)
			defer cancel()
		}
	}
	tc.Call.Args = bytes.Clone(tc.Call.Args)
	out, err := runner.Run(ctx, tc)
	if command {
		return commandResult(ctx, out, err, allowBackground)
	}
	if errors.Is(err, ErrOutcomeUnknown) {
		return nil, err
	}
	if end := ctx.Err(); end != nil {
		return nil, end
	}
	if err != nil {
		return nil, err
	}
	if len(out) > MaxToolBytes {
		return nil, ErrLimit
	}
	if !json.Valid(out) {
		return nil, ErrInvalid
	}
	return out, nil
}
