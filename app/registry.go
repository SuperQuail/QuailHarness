package app

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// An App tool is registered together with its implementation. Handlers receive
// the authorized task and durable call, never an identity from model input.
type appHandler func(*Engine, context.Context, taskRow, callRow) (json.RawMessage, error)

type appTool struct {
	def              core.ToolDef
	run              appHandler
	deferred, writes bool
}

type appCatalog map[string]appTool

var appTools = make(appCatalog)

// BuiltinTool returns a detached base definition. Git, MCP and host callbacks
// require separate bindings and are not selectable through a preset.
func BuiltinTool(name string) (core.ToolDef, bool) {
	if spec, ok := appTools[name]; ok {
		d := spec.def
		d.Schema = slices.Clone(d.Schema)
		return d, true
	}
	return core.BuiltinTool(name)
}

// ValidateToolArgs restores local checks by exact revision, even when the
// offered schema came from a serialized request. Keep any role restrictions.
func ValidateToolArgs(def core.ToolDef, args json.RawMessage) error {
	if spec, ok := appTools[def.Ref.Name]; ok {
		if def.Ref != spec.def.Ref {
			return core.ErrDenied
		}
		spec.def.Schema = def.Schema
		def = spec.def
	}
	return core.ValidateToolArgs(def, args)
}

// DefaultTool reports first-request loading. Host callbacks load immediately.
func DefaultTool(name string) bool {
	if spec, ok := appTools[name]; ok {
		return !spec.deferred
	}
	return core.DefaultTool(name)
}

// WriteTool reports built-ins requiring writable access. Progress, delegation
// and child reports do not grant workspace write access.
func WriteTool(name string) bool {
	if spec, ok := appTools[name]; ok {
		return spec.writes
	}
	return core.WriteTool(name)
}

func reservedTool(name string) bool {
	return toolset.Known(name) || name == "git_status" || name == "git_diff"
}

type fields = map[string]any

func object(props fields, required ...string) fields {
	schema := fields{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func describe(shape fields, text string) fields {
	p := maps.Clone(shape)
	p["description"] = text
	return p
}

type toolAccess int

const (
	managed toolAccess = iota
	managedWrite
)

func (c appCatalog) add(name string, run appHandler, access toolAccess, deferred bool, description string, schema fields, rules core.ToolRules) {
	_, duplicate := c[name]
	_, generic := core.BuiltinTool(name)
	if duplicate || generic || !toolset.Known(name) || run == nil {
		panic("invalid App tool registration: " + name)
	}
	switch name {
	case "todo_list", "todo_write", "task_create", "task_list", "task_update",
		"agent_progress", "agent_result", "agent_wait", "agent_list", "agent_models":
		rules.HideApprovalTimeout = true
	}
	def, err := core.DefineTool(name, description, schema, rules)
	if err != nil {
		panic(err)
	}
	c[name] = appTool{def: def, run: run, deferred: deferred, writes: access == managedWrite}
}

func init() {
	registerTodo(appTools)
	registerTasks(appTools)
	registerAgents(appTools)
	registerMemory(appTools)
	registerArtifacts(appTools)
}

func registerTasks(c appCatalog) {
	str := fields{"type": "string", "minLength": 1}
	list := fields{"type": "array", "items": str}
	positive := fields{"type": "integer", "minimum": 1}
	run := func(e *Engine, ctx context.Context, t taskRow, row callRow) (json.RawMessage, error) {
		return e.taskTool(ctx, t, row.Call)
	}
	c.add("task_create", run, managed, false, "Track multi-step work. Use agent_spawn to delegate it.", object(fields{
		"objective":    describe(str, "Outcome to track."),
		"criteria":     describe(list, "Acceptance checks."),
		"dependencies": describe(list, "Task IDs that must succeed first.")}, "objective"), core.ToolRules{})
	c.add("task_list", run, managed, false, "Check task progress and versions before updates.", object(fields{
		"task_id": describe(str, "Limit to one task."),
		"state":   describe(str, "Filter by exact state.")}), core.ToolRules{})
	c.add("task_update", run, managed, false, "Record progress without changing completion status.", object(fields{
		"task_id": describe(str, "Task to update."), "expected_version": describe(positive, "Current version from task_list."),
		"progress": describe(str, "Changes, checks and blockers.")}, "task_id", "expected_version", "progress"), core.ToolRules{})
}
