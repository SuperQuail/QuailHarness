package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// Only argument errors have model-facing hints. The validator's diagnostic
// can include entire argument values and is reserved for the host.
type argumentError struct {
	cause             error
	hint, code, field string
}

func (e *argumentError) Error() string { return e.cause.Error() }
func (e *argumentError) Unwrap() error { return e.cause }

var argumentField = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,31}$`)

// Diagnose known combinations against the offered schema. In particular, a
// runner may supply a default shell or omit escalation and job controls.
func argumentFormHint(schema *jsonschema.Schema, args map[string]any) string {
	has := func(key string) bool { _, ok := args[key]; return ok }
	if slices.Contains(schema.DependentRequired["sandbox_permissions"], "justification") && has("sandbox_permissions") != has("justification") {
		return "Supply sandbox_permissions and justification together, or omit both."
	}
	if schema.If != nil && schema.Then != nil && slices.Contains(schema.If.Required, "sandbox_permissions") && has("sandbox_permissions") &&
		(args["background"] == true || args["tty"] == true) {
		return "Omit background and tty when requesting sandbox_permissions."
	}
	if len(schema.OneOf) != 2 || schema.OneOf[0] == nil || schema.OneOf[1] == nil {
		return ""
	}
	a, b := schema.OneOf[0].Required, schema.OneOf[1].Required
	switch {
	case slices.Equal(a, []string{"argv"}) && slices.Contains(b, "command"):
		argv, _ := args["argv"].([]any)
		command, _ := args["command"].(string)
		switch {
		case has("argv") == has("command"):
			return "Supply exactly one of argv or command."
		case has("argv") && len(argv) == 0:
			return "Supply a nonempty argv array with the executable in argv[0]."
		case has("command") && strings.TrimSpace(command) == "":
			return "Supply a nonblank command string or use argv for a direct executable."
		case has("command") && !has("shell") && slices.Contains(b, "shell"):
			return "Supply shell with command, or use argv for a direct executable."
		case has("command") && args["shell"] == "none":
			return "Choose a script shell for command, or use argv without shell."
		case has("argv") && has("shell") && args["shell"] != "none":
			return "Omit shell when using argv."
		}
	case slices.Equal(a, []string{"path"}) && slices.Equal(b, []string{"name", "text"}):
		if has("path") == has("name") || has("name") != has("text") {
			return "Supply either path alone or both name and text."
		}
	case slices.Equal(a, []string{"query"}) && slices.Equal(b, []string{"select"}):
		if has("query") == has("select") {
			return "Supply exactly one of query or select."
		}
	case slices.Equal(a, []string{"patch_ref"}) && slices.Equal(b, []string{"patch"}):
		if has("patch") == has("patch_ref") {
			return "Supply exactly one of patch or patch_ref."
		}
	}
	return ""
}

func schemaArgumentError(cause error, schema *jsonschema.Schema, args map[string]any) *argumentError {
	const fallback = "Check the field names, required fields, types and constraints in the tool schema."
	bad := &argumentError{cause: cause, hint: fallback, code: "invalid_value"}
	if len(args) > 64 || len(schema.Properties) > 64 || len(schema.Required) > 64 {
		return bad
	}
	var missing, unlisted, fields []string
	for _, name := range schema.Required {
		if _, ok := args[name]; !ok {
			missing = append(missing, name)
		}
	}
	// The schema library decodes additionalProperties:false as {"not":{}}.
	if len(schema.PatternProperties) == 0 && reflect.DeepEqual(schema.AdditionalProperties, &jsonschema.Schema{Not: &jsonschema.Schema{}}) {
		for name := range args {
			if _, ok := schema.Properties[name]; !ok {
				bad.code = "unknown_field"
				if argumentField.MatchString(name) {
					unlisted = append(unlisted, name)
				}
			}
		}
	}
	if len(missing) == 0 && bad.code != "unknown_field" {
		if hint := argumentFormHint(schema, args); hint != "" {
			bad.hint = hint
			return bad
		}
	}
	for name, property := range schema.Properties {
		if property != nil && property.Type != "" {
			name += " (" + property.Type + ")"
		}
		fields = append(fields, name)
	}
	slices.Sort(fields)
	hint := "Arguments do not match the tool schema."
	if len(unlisted) > 0 {
		slices.Sort(unlisted)
		bad.field = unlisted[0]
		hint += fmt.Sprintf(" Fields not listed in the schema: %q.", unlisted)
	}
	if len(missing) > 0 {
		bad.code, bad.field = "missing_field", missing[0]
		hint += fmt.Sprintf(" Missing required fields: %q.", missing)
	}
	if len(fields) > 0 {
		hint += " Defined fields: " + strings.Join(fields, ", ") + "."
	}
	if len(hint) <= 1024 {
		bad.hint = hint
	}
	return bad
}

// ValidateToolBatch strictly validates the supplied calls without rewriting
// them. A nonempty result rejects the entire batch.
func ValidateToolBatch(defs []ToolDef, calls []ProposedCall) ([]ToolOutput, error) {
	_, feedback, err := checkToolBatch(defs, calls, false)
	return feedback, err
}

// PrepareToolBatch returns an independent execution copy for authorization.
// Keep the original calls in model history. Feedback is nil on success. When
// present it is aligned with calls: skip slots with a nonempty CallID. Only
// independent built-in reads can proceed alongside bad arguments. Protocol,
// permission, configuration and size errors reject the batch before execution.
func PrepareToolBatch(defs []ToolDef, calls []ProposedCall) ([]ProposedCall, []ToolOutput, error) {
	return checkToolBatch(defs, calls, true)
}

func checkToolBatch(defs []ToolDef, calls []ProposedCall, prepare bool) ([]ProposedCall, []ToolOutput, error) {
	if len(calls) > 128 {
		return nil, nil, fmt.Errorf("%w: more than 128 tool calls in one reply", ErrLimit)
	}
	visible := make(map[ToolRef]ToolDef, len(defs))
	for _, def := range defs {
		visible[def.Ref] = def
	}
	seen := make(map[string]bool, len(calls))
	independent := prepare
	var feedback []ToolOutput
	if prepare {
		calls = slices.Clone(calls)
	}
	for i, call := range calls {
		if call.CallID == "" || seen[call.CallID] {
			return nil, nil, fmt.Errorf("%w: missing or duplicate tool call ID", ErrInvalid)
		}
		seen[call.CallID] = true
		def, ok := visible[call.Tool]
		if !ok {
			return nil, nil, fmt.Errorf("%w: unavailable tool or version", ErrDenied)
		}
		// Validate the original first. Decoding straight into a map would
		// silently drop duplicate keys or hide excessive nesting.
		err := validateToolArgs(def, call.Args, prepare)
		if prepare && err != ErrLimit {
			spec, builtin := builtins[call.Tool.Name]
			builtin = builtin && spec.def.Ref == call.Tool
			if independent {
				kind, _ := schedulingTargets(call)
				// Accept only the canonical full or projected built-in read.
				independent = builtin && kind == "read" && (bytes.Equal(spec.def.Schema, def.Schema) ||
					bytes.Equal(ModelTool(spec.def).Schema, def.Schema))
			}
			bad, _ := err.(*argumentError)
			var args json.RawMessage
			// An excessive-depth error is also invalid_value and may precede
			// a duplicate key. Never re-encode such an object through a map.
			if rules := def.argumentRules(); rules != nil && (err == nil || bad != nil && bad.code == "invalid_value" && uniqueToolKeys(json.NewDecoder(bytes.NewReader(call.Args)), 0)) {
				args = normalizeModelArgs(call, rules.IntegerFields)
			}
			if args == nil {
				args = bytes.Clone(call.Args)
			} else {
				err = validateToolArgs(def, args, prepare)
			}
			calls[i].Args = args
			if err == nil && builtin && call.Tool.Name == "exec_command" {
				calls[i].Args, err = BindCommandShell(def, calls[i].Args)
			}
		}
		if err == nil {
			continue
		}
		if err == ErrLimit {
			return nil, nil, fmt.Errorf("%w: tool arguments exceed size limit", ErrLimit)
		}
		bad, ok := err.(*argumentError)
		if !ok {
			return nil, nil, err
		}
		if feedback == nil {
			feedback = make([]ToolOutput, len(calls))
		}
		data := map[string]string{
			"error": "invalid_arguments", "tool": call.Tool.Name, "reason": bad.hint,
			"reason_code": bad.code, "phase": "validation", "retry": "after_correction",
			"next": "Correct the arguments and retry this call.",
		}
		if bad.code == "invalid_cwd" {
			data["next"] = "Omit cwd or use a workspace-relative directory without '..'."
		}
		if argumentField.MatchString(bad.field) {
			data["field"] = bad.field
		}
		feedback[i] = ToolOutput{CallID: call.CallID, Failed: true, Data: raw(data)}
	}
	if !independent {
		for i := range feedback {
			if feedback[i].CallID == "" {
				feedback[i] = ToolOutput{CallID: calls[i].CallID, Failed: true, Data: raw(map[string]string{
					"error": "batch_skipped", "phase": "validation", "retry": "after_correction",
					"next": "Another call was invalid. Retry this call if still needed.",
				})}
			}
		}
	}
	return calls, feedback, nil
}

// Coerce only explicitly listed controls on known tool revisions. In
// particular, never infer paths, command text/argv, write or approval options.
// Keep unknown fields for validation against the exact offered schema.
func normalizeModelArgs(call ProposedCall, numbers []string) json.RawMessage {
	var flag string
	switch call.Tool.Name {
	case "grep":
		numbers, flag = []string{"context"}, "ignore_case"
	case "glob":
	case "list_dir":
		numbers = []string{"depth"}
	case "read_file":
		numbers = []string{"start", "end"}
	case "result_read":
		numbers = []string{"offset", "limit"}
	case "job_output":
		numbers = []string{"cursor", "wait_ms"}
	case "exec_command":
		numbers, flag = []string{"timeout_ms", "wait_ms"}, "parallel"
	default:
		if len(numbers) == 0 {
			return nil
		}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(call.Args, &fields) != nil {
		return nil
	}
	changed := false
	for _, key := range numbers {
		v := fields[key]
		if len(v) == 0 {
			continue
		}
		var text string
		if v[0] == '"' {
			if json.Unmarshal(v, &text) != nil {
				continue
			}
		} else {
			// JSON Schema accepts e.g. 2.0 as an integer, Go int does not.
			integer, frac, ok := strings.Cut(string(v), ".")
			if !ok || strings.Trim(frac, "0") != "" {
				continue
			}
			text = integer
		}
		if n, err := strconv.ParseUint(text, 10, 53); err == nil {
			fields[key] = raw(n)
			changed = true
		}
	}
	if flag != "" {
		var value string
		if json.Unmarshal(fields[flag], &value) == nil && (value == "true" || value == "false") {
			fields[flag] = json.RawMessage(value)
			changed = true
		}
	}
	switch call.Tool.Name {
	case "grep", "glob", "list_dir":
		if v := fields["cursor"]; len(v) > 0 {
			if _, err := strconv.ParseUint(string(v), 10, 53); err == nil {
				fields["cursor"] = raw(string(v))
				changed = true
			}
		}
		if v := fields["exclude"]; call.Tool.Name != "list_dir" && len(v) > 0 && v[0] == '"' {
			fields["exclude"] = raw([]json.RawMessage{v})
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return raw(fields)
}
