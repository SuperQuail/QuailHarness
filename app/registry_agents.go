package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// ValidFileHint checks a workspace-relative file name without resolving it or
// granting access. Interpret both path separators even on a Unix host.
func ValidFileHint(p string) bool {
	p = strings.ReplaceAll(p, `\`, "/")
	return utf8.ValidString(p) && strings.TrimSpace(p) == p && !strings.ContainsFunc(p, unicode.IsControl) &&
		p != "." && !strings.HasSuffix(p, "/.") && !strings.HasSuffix(p, "/") && filepath.IsLocal(p) && !strings.Contains(p, ":") && !slices.Contains(strings.Split(p, "/"), "..")
}

func checkDelegation(value map[string]any) (string, string) {
	files, _ := value["files"].([]any)
	for _, file := range files {
		p, _ := file.(string)
		if !ValidFileHint(p) {
			return "files", "Use workspace-relative file paths without parent traversal."
		}
	}
	refs, _ := value["artifact_refs"].([]any)
	for _, item := range refs {
		ref, _ := item.(string)
		if strings.TrimSpace(ref) == "" || strings.ContainsAny(ref, `/\`) || strings.ContainsFunc(ref, unicode.IsControl) {
			return "artifact_refs", "Use artifact IDs or references, never file paths."
		}
	}
	return "", ""
}

func isChildTool(name string) bool { return name == "agent_result" || name == "agent_progress" }

func registerAgents(c appCatalog) {
	str := fields{"type": "string", "minLength": 1}
	enum := func(v ...string) fields { return fields{"type": "string", "enum": v} }
	natural := fields{"type": "integer", "minimum": 0}
	positive := fields{"type": "integer", "minimum": 1}
	list := fields{"type": "array", "items": str}
	ids := fields{"type": "array", "items": str, "minItems": 1, "uniqueItems": true}
	instance := describe(str, "Direct child's instance_id.")
	run := func(e *Engine, ctx context.Context, t taskRow, row callRow) (json.RawMessage, error) {
		return e.agentTool(ctx, t, row.Call, row.Result.CallID)
	}
	c.add("agent_spawn", run, managed, false, "Delegate independent work without chat history. Follow up by instance_id. Track by task_id.", object(fields{
		"role":          describe(str, "Listed role. Omit for default."),
		"task":          describe(str, "Goal, context, limits and expected result."),
		"artifact_refs": describe(list, "Authorized artifact IDs or refs, never file paths."),
		"files":         describe(list, "Workspace-relative file hints only. No access granted."),
		"isolation":     describe(fields{"type": "string", "const": "read_only"}, "Use read_only to forbid changes.")}, "task"), core.ToolRules{Check: checkDelegation})
	c.add("agent_send", run, managed, false, "Send instructions to an existing child.", object(fields{
		"instance_id": instance, "type": describe(str, "Message label."),
		"text":          describe(str, "Follow-up instructions."),
		"artifact_refs": describe(list, "Only artifact references from this child's assignment.")}, "instance_id", "text"), core.ToolRules{Check: checkDelegation})
	c.add("agent_wait", run, managed, false, "Wait for one event. Only agent.finished carries a report. Timeout ends this wait without cancelling the child.", object(fields{
		"instance_ids": describe(ids, "Direct child IDs to watch."),
		"cursor":       describe(natural, "Resume from the returned cursor, including after timeout."),
		"timeout_ms":   describe(natural, "Wait in ms. Omitted or zero means 30000. Capped at 300000.")}, "instance_ids"), core.ToolRules{IntegerFields: []string{"timeout_ms"}})
	c.add("agent_interrupt", run, managed, false, "Request cancellation. Check the state. Completed actions remain.", object(fields{
		"instance_id": instance, "reason": describe(str, "Reason to stop."),
		"scope": describe(enum("instance", "subtree"), "Scope hint. Dependent work may also stop.")}, "instance_id", "reason"), core.ToolRules{})
	c.add("agent_list", run, managed, true, "List direct children, task IDs and states.", object(fields{
		"state": describe(str, "Filter by exact state.")}), core.ToolRules{})
	c.add("agent_models", run, managed, true, "Check the role's bound model. An empty list means no match.", object(fields{
		"role": describe(str, "Omit for default."), "requires": describe(list, "Required capabilities, e.g. vision.")}), core.ToolRules{})
	c.add("agent_handoff", run, managed, true, "Propose transfer to a running child. Stay responsible until accepted.", object(fields{
		"target": describe(str, "Recipient's instance_id."), "task_version": describe(positive, "Current task version."),
		"packet_ref": describe(str, "Authorized artifact with state, evidence and next steps.")}, "target", "task_version", "packet_ref"), core.ToolRules{})
	c.add("agent_progress", run, managed, false, "Send a progress update to your direct parent and continue working.", object(fields{
		"text": describe(str, "Progress, findings or questions for the parent.")}, "text"), core.ToolRules{})
	c.add("agent_result", run, managed, false, "Report to the parent after accounting for delegated work. Call alone as your last action.", object(fields{
		"summary":   describe(str, "Conclusion or outcome."),
		"evidence":  describe(list, "Verifiable findings with sources."),
		"artifacts": describe(list, "References to your outputs."), "changes": describe(list, "Changes made."),
		"verification": describe(object(fields{"ran": describe(list, "Checks and results."), "not_run": describe(list, "Skipped checks and reasons.")}), "Verification status."),
		"blockers":     describe(list, "Obstacles to completion."), "open_questions": describe(list, "Decisions still needed.")}, "summary"), core.ToolRules{})
}
