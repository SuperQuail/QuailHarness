package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// MCPSource is an optional extension adapter. The host authenticates the
// server, verifies read-only claims, and owns transport and credentials.
// CallTool receives the original server reference and the durable action ID.
type MCPSource interface {
	ExtensionSource
	DiscoverTools(ctx context.Context, serverID string) ([]MCPTool, error)
	CallTool(ctx context.Context, serverID string, call core.ToolContext) (json.RawMessage, error)
}

// MCPTool defaults to a write capability. ReadOnly must come from the trusted
// adapter after verification, never directly from a remote annotation.
type MCPTool struct {
	Definition core.ToolDef
	ReadOnly   bool
}

// WithExtensions installs a host adapter. Root tasks with tool_search may
// discover the selected servers lazily. With no IDs only explicitly bound
// MCP tools are discoverable. This option never adds tools or grants access.
func WithExtensions(source ExtensionSource, serverIDs ...string) EngineOption {
	ids := slices.Clone(serverIDs)
	return func(c *Config) { c.Extensions = source; c.MCPServers = slices.Clone(ids) }
}

func serverEnabled(s Server) bool {
	switch strings.ToLower(strings.TrimSpace(s.State)) {
	case "", "ready", "active", "connected", "enabled", "online", "available", "running":
		return true
	}
	return false
}

func isMCP(ref core.ToolRef) bool {
	return strings.HasPrefix(ref.Name, "mcp_") && strings.HasPrefix(ref.Version, "mcp/")
}

func mcpPrefix(server string) string { return "mcp_" + digest([]byte(server))[:16] + "_" }

func (e *Engine) needsLoad(ref core.ToolRef) bool {
	return !e.gitTool(ref) && (!DefaultTool(ref.Name) || isMCP(ref))
}

type mcpBinding struct {
	server   string
	original core.ToolRef
	def      core.ToolDef
	readOnly bool
}

func (e *Engine) mcpCatalog(ctx context.Context, server Server) ([]mcpBinding, error) {
	source, ok := e.cfg.Extensions.(MCPSource)
	if !ok {
		return nil, core.ErrUnsupported
	}
	if e.cfg.Policy == nil || !serverEnabled(server) {
		return nil, core.ErrDenied
	}
	items, err := source.DiscoverTools(ctx, server.ID)
	if err != nil {
		return nil, err
	}
	if len(items) > 512 {
		return nil, core.ErrLimit
	}
	defs := make([]mcpBinding, 0, len(items))
	seen := make(map[string]bool)
	prefix := mcpPrefix(server.ID)
	for _, item := range items {
		def := item.Definition
		ref := def.Ref
		if !core.ValidToolName(ref.Name) || strings.TrimSpace(ref.Version) == "" || strings.TrimSpace(def.Description) == "" {
			return nil, core.ErrInvalid
		}
		if len(def.Schema) > core.MaxToolBytes || len(def.Description) > 16384 {
			return nil, core.ErrLimit
		}
		if _, err = core.ResolveToolSchema(def); err != nil {
			return nil, err
		}
		// Canonicalize the schema before hashing and persisting it.
		schema, err := decodeObject(def.Schema)
		if err != nil {
			return nil, core.ErrInvalid
		}
		def.Schema = raw(schema)
		name := ref.Name
		if len(prefix)+len(name) > 64 {
			name = name[:30] + "_" + digest([]byte(name))[:10]
		}
		name = prefix + name
		if seen[name] {
			return nil, core.ErrConflict
		}
		seen[name] = true
		def.Ref = core.ToolRef{Name: name, Version: "mcp/" + digest(raw([]any{server.ID, def, item.ReadOnly}))}
		if _, ok = e.defs[def.Ref]; ok {
			return nil, core.ErrConflict
		}
		defs = append(defs, mcpBinding{server.ID, ref, def, item.ReadOnly})
	}
	slices.SortFunc(defs, func(a, b mcpBinding) int { return strings.Compare(a.def.Ref.Name, b.def.Ref.Name) })
	return defs, nil
}

// DiscoverMCP explicitly binds the current server catalog to one task.
// The model can search and load those refs, but cannot add another server.
func (e *Engine) DiscoverMCP(ctx context.Context, taskID, serverID string) ([]core.ToolDef, error) {
	if taskID == "" || serverID == "" {
		return nil, core.ErrInvalid
	}
	t, err := read[taskRow](ctx, e, "tasks", taskID)
	if err != nil {
		return nil, err
	}
	if !containsTool(t.Tools, "tool_search") || terminal(t.State) || t.Cancel || e.cfg.Policy == nil {
		return nil, core.ErrDenied
	}
	servers, err := e.Extensions().Servers(ctx, t.Scope)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(servers, func(s Server) bool { return s.ID == serverID })
	if i < 0 {
		return nil, core.ErrDenied
	}
	return e.bindMCP(ctx, t, servers[i])
}

func (e *Engine) discoverSelected(ctx context.Context, taskID string) error {
	if len(e.cfg.MCPServers) == 0 || e.cfg.Policy == nil {
		return nil
	}
	t, err := read[taskRow](ctx, e, "tasks", taskID)
	if err != nil {
		return err
	}
	if t.InstanceID != "" || t.ParentID != "" || !containsTool(t.Tools, "tool_search") || terminal(t.State) || t.Cancel {
		return nil
	}
	model, err := e.resolveModel(ctx, t.ModelID)
	if err != nil || !core.SupportsTools(model) {
		return err
	}
	servers, err := e.Extensions().Servers(ctx, t.Scope)
	if err != nil {
		return err
	}
	for _, server := range servers {
		if !slices.Contains(e.cfg.MCPServers, server.ID) || !serverEnabled(server) {
			continue
		}
		if _, err = e.bindMCP(ctx, t, server); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) bindMCP(ctx context.Context, t taskRow, server Server) ([]core.ToolDef, error) {
	items, err := e.mcpCatalog(ctx, server)
	if err != nil {
		return nil, err
	}
	mode, err := e.effectiveMode(ctx, t)
	if err != nil {
		return nil, err
	}
	var defs []core.ToolDef
	for _, b := range items {
		if !b.readOnly && mode == core.ReadOnly {
			continue
		}
		if slices.ContainsFunc(t.Tools, func(r core.ToolRef) bool { return r.Name == b.def.Ref.Name && !isMCP(r) }) {
			return nil, core.ErrConflict
		}
		defs = append(defs, b.def)
	}
	err = e.update(ctx, func(tx Transaction) error {
		task, err := get[taskRow](tx, "tasks", t.ID)
		if err != nil {
			return err
		}
		if task.Scope != t.Scope || task.Cancel || terminal(task.State) || !containsTool(task.Tools, "tool_search") {
			return core.ErrDenied
		}
		prefix := mcpPrefix(server.ID)
		stale := func(r core.ToolRef) bool {
			return isMCP(r) && strings.HasPrefix(r.Name, prefix) && !slices.ContainsFunc(defs, func(d core.ToolDef) bool { return d.Ref == r })
		}
		old := slices.Clone(task.Tools)
		task.Tools = slices.DeleteFunc(task.Tools, stale)
		task.Loaded = slices.DeleteFunc(task.Loaded, stale)
		for _, d := range defs {
			if err = ensureTool(tx, d); err != nil {
				return err
			}
			if !hasRef(task.Tools, d.Ref) {
				task.Tools = append(task.Tools, d.Ref)
			}
		}
		if slices.Equal(old, task.Tools) {
			return nil
		}
		task.Version++
		return put(tx, "tasks", task.ID, task)
	})
	if err != nil {
		return nil, err
	}
	return defs, nil
}

// A lookup lives for one catalog request. Refreshing a long-lived in-memory
// cache would let a removed capability survive a revocation or a restart.
type mcpLookup struct {
	servers []Server
	catalog map[string][]mcpBinding
	mode    core.AccessMode
}

func (l *mcpLookup) resolve(ctx context.Context, e *Engine, t taskRow, ref core.ToolRef) (mcpBinding, error) {
	if !hasRef(t.Tools, ref) || !containsTool(t.Tools, "tool_search") || e.cfg.Policy == nil {
		return mcpBinding{}, core.ErrDenied
	}
	if l.catalog == nil {
		var err error
		l.servers, err = e.Extensions().Servers(ctx, t.Scope)
		if err != nil {
			return mcpBinding{}, err
		}
		l.mode, err = e.effectiveMode(ctx, t)
		if err != nil {
			return mcpBinding{}, err
		}
		l.catalog = make(map[string][]mcpBinding)
	}
	for _, server := range l.servers {
		if !strings.HasPrefix(ref.Name, mcpPrefix(server.ID)) {
			continue
		}
		defs, ok := l.catalog[server.ID]
		if !ok {
			var err error
			defs, err = e.mcpCatalog(ctx, server)
			if err != nil {
				return mcpBinding{}, err
			}
			l.catalog[server.ID] = defs
		}
		for _, b := range defs {
			if b.def.Ref == ref && (b.readOnly || l.mode != core.ReadOnly) {
				return b, nil
			}
		}
	}
	return mcpBinding{}, core.ErrDenied
}

func (e *Engine) toolDefinition(ctx context.Context, t taskRow, ref core.ToolRef) (core.ToolDef, error) {
	return new(mcpLookup).definition(ctx, e, t, ref)
}

func (l *mcpLookup) definition(ctx context.Context, e *Engine, t taskRow, ref core.ToolRef) (core.ToolDef, error) {
	if def, ok := e.defs[ref]; ok {
		if e.worktrees != nil && t.Workspace.ID == "" && (ref.Name == "exec_command" || strings.HasPrefix(ref.Name, "job_")) {
			return core.ToolDef{}, core.ErrDenied
		}
		if ref.Name == "exec_command" || ref.Name == "agent_spawn" && e.worktrees != nil {
			mode, err := e.effectiveMode(ctx, t)
			if err != nil {
				return core.ToolDef{}, err
			}
			if ref.Name == "agent_spawn" {
				return e.spawnDefinition(def, mode)
			}
			runner := e.cfg.Runner
			if e.worktrees != nil {
				// The isolated runner never supports an unsandboxed retry.
				runner = nil
			}
			def = core.CommandToolForMode(def, mode, runner)
		}
		if ref.Name == "exec_command" && !e.canManageJobs(t, true) {
			var schema map[string]any
			if err := decode(def.Schema, &schema); err != nil {
				return core.ToolDef{}, err
			}
			props := schema["properties"].(map[string]any)
			delete(props, "tty")
			then, _ := schema["then"].(map[string]any)
			conditional, _ := then["properties"].(map[string]any)
			delete(conditional, "tty")
			if !e.canManageJobs(t, false) {
				delete(props, "background")
				delete(schema, "if")
				delete(schema, "then")
				delete(props, "wait_ms")
			}
			def.Schema = raw(schema)
		}
		return def, nil
	}
	if !isMCP(ref) {
		return core.ToolDef{}, fmt.Errorf("%w: %s", core.ErrUnsupported, ref.Name)
	}
	b, err := l.resolve(ctx, e, t, ref)
	return b.def, err
}

func (e *Engine) callMCP(ctx context.Context, t taskRow, c callRow) (json.RawMessage, error) {
	var l mcpLookup
	b, err := l.resolve(ctx, e, t, c.Call.Tool)
	if err != nil {
		return nil, err
	}
	source, ok := e.cfg.Extensions.(MCPSource)
	if !ok {
		return nil, core.ErrUnsupported
	}
	call := c.Call
	call.Tool = b.original
	call.Args = slices.Clone(call.Args)
	tc := t.toolContext("", l.mode, call, c.Result.ActionID)
	data, err := source.CallTool(ctx, b.server, tc)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !json.Valid(data) || len(data) > core.MaxToolBytes {
		return nil, errUnknown
	}
	return data, nil
}
