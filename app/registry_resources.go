package app

import (
	"context"
	"encoding/json"

	"github.com/superquail/quailharness/core"
)

func runResource(e *Engine, ctx context.Context, t taskRow, row callRow) (json.RawMessage, error) {
	return e.resourceTool(ctx, t, row.Call)
}

func registerMemory(c appCatalog) {
	str := fields{"type": "string", "minLength": 1}
	positive := fields{"type": "integer", "minimum": 1}
	list := fields{"type": "array", "items": str}
	memory := describe(str, "ID from memory_search.")
	c.add("memory_search", runResource, managed, true, "Search memory. Read the full entry before relying on an excerpt.", object(fields{
		"query": describe(str, "Text to match.")}, "query"), core.ToolRules{})
	c.add("memory_read", runResource, managed, true, "Read a memory and check its source and freshness.", object(fields{
		"memory_id": memory, "purpose": describe(str, "Reason for reading.")}, "memory_id", "purpose"), core.ToolRules{})
	c.add("memory_save", runResource, managedWrite, true, "Save a sourced fact. Check for duplicates. Exclude secrets and temporary notes.", object(fields{
		"text": describe(str, "Fact or preference."), "sources": describe(list, "One or more supporting references."),
		"retention": describe(str, "project, session, task, duration (24h), or future RFC3339 time.")}, "text", "sources"), core.ToolRules{})
	c.add("memory_update", runResource, managedWrite, true, "Read before correcting a memory. Reread on conflict.", object(fields{
		"memory_id": memory, "expected_version": describe(positive, "Version from memory_read."),
		"text": describe(str, "Full corrected text.")}, "memory_id", "expected_version", "text"), core.ToolRules{})
	c.add("memory_forget", runResource, managedWrite, true, "Remove a memory from future recall. Existing conversations and tool receipts remain intact.", object(fields{
		"memory_id": memory, "scope": describe(str, "Omit for the task scope.")}, "memory_id"), core.ToolRules{})
}

func registerArtifacts(c appCatalog) {
	str := fields{"type": "string", "minLength": 1}
	positive := fields{"type": "integer", "minimum": 1}
	start := describe(positive, "First line, starting at 1.")
	end := describe(positive, "Last line, inclusive.")
	c.add("artifact_read", runResource, managed, true, "Read a text artifact or line range.", object(fields{
		"artifact_id": describe(str, "ID from artifact_list or artifact_publish."), "version": describe(positive, "Expected artifact version."), "start": start, "end": end}, "artifact_id"), core.ToolRules{IntegerFields: []string{"start", "end"}})
	c.add("artifact_list", runResource, managed, true, "List visible artifacts.", object(fields{
		"kind": describe(str, "Filter by kind.")}), core.ToolRules{})
	publish := object(fields{
		"path":  describe(str, "Workspace file. Requires read_file. Omit name and text."),
		"scope": describe(str, "Omit for the task scope."),
		"name":  describe(str, "Name for inline text."),
		"text":  describe(fields{"type": "string"}, "Inline contents. Requires name.")})
	publish["oneOf"] = []fields{
		{"required": []string{"path"}, "not": fields{"anyOf": []fields{{"required": []string{"text"}}, {"required": []string{"name"}}}}},
		{"required": []string{"name", "text"}, "not": fields{"required": []string{"path"}}},
	}
	c.add("artifact_publish", runResource, managedWrite, true, "Publish a file or inline text. Share the returned reference with children.", publish, core.ToolRules{})
}
