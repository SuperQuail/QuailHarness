package core

import (
	"encoding/json"
	"maps"
	"slices"
)

// ModelTool hides host-supplied preconditions and unnecessary approval
// controls. Keep the original Ref and the full host schema for execution.
func ModelTool(d ToolDef) ToolDef {
	var hidden []string
	switch d.Ref.Name {
	case "move_path":
		d.Description = "Read the source first. Move it to a new path only." + localPathGuidance
		fallthrough
	case "write_file", "edit_file", "edit_notebook", "delete_path", "apply_patch":
		hidden = []string{"baseline", "baselines", "expected_version", "overwrite"}
	default:
		if rules := d.argumentRules(); rules == nil || !rules.HideApprovalTimeout {
			return d
		}
		hidden = []string{"approval_timeout_ms"}
	}
	var schema, props map[string]json.RawMessage
	var required []string
	if json.Unmarshal(d.Schema, &schema) != nil || json.Unmarshal(schema["properties"], &props) != nil {
		return d
	}
	if r := schema["required"]; r != nil && json.Unmarshal(r, &required) != nil {
		return d
	}
	for _, key := range hidden {
		delete(props, key)
		required = slices.DeleteFunc(required, func(s string) bool { return s == key })
	}
	schema["properties"] = raw(props)
	if len(required) == 0 {
		delete(schema, "required")
	} else {
		schema["required"] = raw(required)
	}
	d.Schema = raw(schema)
	return d
}

// ModelToolData projects only the top-level metadata of a file result.
// Never filter arbitrary keys inside user content or non-file tools.
func ModelToolData(name string, data json.RawMessage) json.RawMessage {
	switch name {
	case "read_file", "read_image", "write_file", "edit_file", "edit_notebook", "delete_path", "apply_patch", "move_path":
	default:
		return data
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(data, &body) != nil || body == nil {
		return data
	}
	changed := false
	if name == "apply_patch" && body["versions"] != nil {
		var versions map[string]string
		if json.Unmarshal(body["versions"], &versions) == nil && len(versions) > 0 {
			body["paths"] = raw(slices.Sorted(maps.Keys(versions)))
		}
	}
	for _, field := range []string{"version", "versions", "previous_version", "previous_versions", "baseline", "baselines", "expected_version"} {
		if _, ok := body[field]; ok {
			delete(body, field)
			changed = true
		}
	}
	if !changed {
		return data
	}
	return raw(body)
}

// ProjectFileMessages changes only detached tool results. In particular the
// assistant's original arguments and any signed replay blocks stay verbatim.
func ProjectFileMessages(messages []Message) {
	for i := range messages {
		m := &messages[i]
		if m.Role != "tool" || len(m.Parts) != 1 || m.Parts[0].Kind != "tool_result" || m.Parts[0].Failed {
			continue
		}
		p := m.Parts[0]
		text := string(ModelToolData(p.Tool.Name, json.RawMessage(p.Text)))
		if text != p.Text {
			m.Text, p.Text = text, text
			m.Parts = []Part{p}
		}
	}
}

// ProjectFileOutputs removes machine fields before generic head/tail clipping
// can quote them. Text pages need the revision while making a shorter cursor.
func ProjectFileOutputs(outputs []ToolOutput, calls []ProposedCall, window int, locate func(int) string) []ToolOutput {
	if len(outputs) != len(calls) {
		return nil
	}
	view := slices.Clone(outputs)
	for i, c := range calls {
		if !view[i].Failed && c.Tool.Name != "read_file" {
			view[i].Data = ModelToolData(c.Tool.Name, view[i].Data)
		}
	}
	view = PreviewToolOutputs(view, window, locate)
	for i := range view {
		if !view[i].Failed && calls[i].Tool.Name == "read_file" {
			view[i].Data = ModelToolData("read_file", view[i].Data)
		}
	}
	return view
}
