package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/superquail/quailharness/core/toolset"
)

// ToolRegistry is a concurrency-safe catalog. Agents capture their own snapshot
// on construction. A registry's zero value is ready to use.
type ToolRegistry struct {
	mu       sync.RWMutex
	defs     []ToolDef
	handlers map[ToolRef]Handler
}

func NewToolRegistry() *ToolRegistry { return &ToolRegistry{} }

var toolNamePattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")

func ValidToolName(name string) bool { return toolNamePattern.MatchString(name) }
func (reg *ToolRegistry) Register(def ToolDef, handler Handler) error {
	ref := def.Ref
	if reg == nil || handler == nil || !toolNamePattern.MatchString(ref.Name) ||
		ref.Version == "" || strings.TrimSpace(ref.Version) != ref.Version ||
		strings.TrimSpace(def.Description) == "" {
		return fmt.Errorf("%w: missing tool name, version, description or handler", ErrInvalid)
	}
	if toolset.Known(ref.Name) {
		return fmt.Errorf("%w: %s is reserved", ErrConflict, ref.Name)
	}
	def.Schema = bytes.Clone(def.Schema)
	if _, err := ResolveToolSchema(def); err != nil {
		return err
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.handlers == nil {
		reg.handlers = make(map[ToolRef]Handler)
	}
	if _, ok := reg.handlers[ref]; ok {
		return fmt.Errorf("%w: %s@%s already registered", ErrConflict, ref.Name, ref.Version)
	}
	reg.defs = append(reg.defs, def)
	reg.handlers[ref] = handler
	return nil
}

func (reg *ToolRegistry) Snapshot() ([]ToolDef, map[ToolRef]Handler) {
	handlers := make(map[ToolRef]Handler)
	if reg == nil {
		return nil, handlers
	}
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	defs := slices.Clone(reg.defs)
	for i, def := range defs {
		defs[i].Schema = bytes.Clone(def.Schema)
		handlers[def.Ref] = reg.handlers[def.Ref]
	}
	return defs, handlers
}

func ResolveToolSchema(def ToolDef) (*jsonschema.Resolved, error) {
	var schema jsonschema.Schema
	if err := json.Unmarshal(def.Schema, &schema); err != nil || schema.Type != "object" {
		return nil, fmt.Errorf("%w: %s requires an object schema", ErrInvalid, def.Ref.Name)
	}
	rs, err := schema.Resolve(nil) // no network loader for external references
	if err != nil {
		return nil, fmt.Errorf("%w: %s schema: %v", ErrInvalid, def.Ref.Name, err)
	}
	return rs, nil
}

// ToolRules adds local checks to a trusted definition. Check must be pure,
// safe for concurrent use and return only model-safe field names and hints.
// An empty hint accepts the arguments. IntegerFields allows model proposals
// to encode the listed non-negative integers as decimal strings.
type ToolRules struct {
	Check         func(map[string]any) (field, hint string)
	IntegerFields []string
	// HideApprovalTimeout omits the approval deadline from the model's
	// schema only. It does not change host validation or authorization.
	HideApprovalTimeout bool
}

type definitionRules struct {
	ToolRules
	ref     ToolRef
	schema  []byte
	resolve func() (*jsonschema.Resolved, error)
}

// DefineTool builds a versioned object definition with the standard approval
// deadline. It neither registers the tool nor grants permission. Narrowing the
// returned schema for a request retains the revision and local constraints.
func DefineTool(name, description string, schema map[string]any, rules ToolRules) (ToolDef, error) {
	props, ok := schema["properties"].(map[string]any)
	if !ValidToolName(name) || strings.TrimSpace(description) == "" || schema["type"] != "object" || !ok || props == nil {
		return ToolDef{}, ErrInvalid
	}
	schema, props = maps.Clone(schema), maps.Clone(props)
	props["approval_timeout_ms"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647, "description": "Approval wait in ms. Expiry denies. Omit to wait."}
	schema["properties"] = props
	b, err := json.Marshal(schema)
	if err != nil {
		return ToolDef{}, err
	}
	ref := ToolRef{Name: name, Version: builtinRevision(b)}
	rules.IntegerFields = slices.Clone(rules.IntegerFields)
	base := ToolDef{Ref: ref, Description: description, Schema: b}
	return ToolDef{Ref: ref, Description: description, Schema: bytes.Clone(b), rules: &definitionRules{
		ToolRules: rules, ref: ref, schema: b,
		resolve: sync.OnceValues(func() (*jsonschema.Resolved, error) { return ResolveToolSchema(base) }),
	}}, nil
}

func (def ToolDef) argumentRules() *definitionRules {
	if def.rules != nil && def.rules.ref == def.Ref {
		return def.rules
	}
	if spec, ok := builtins[def.Ref.Name]; ok && spec.def.Ref == def.Ref {
		return spec.def.rules
	}
	return nil
}

func ValidateToolArgs(def ToolDef, args json.RawMessage) error {
	return validateToolArgs(def, args, false)
}

func validCommandCWD(cwd string) bool {
	return strings.TrimSpace(cwd) != "" && localPath(strings.ReplaceAll(cwd, `\`, "/"))
}

func validateToolArgs(def ToolDef, args json.RawMessage, modelProposal bool) error {
	if len(args) > MaxToolBytes {
		return ErrLimit
	}
	var value map[string]any
	if err := json.Unmarshal(args, &value); err != nil || value == nil || !utf8.Valid(args) {
		return fmt.Errorf("%w: %s expects a JSON object", ErrInvalid, def.Ref.Name)
	}
	if err := validateToolKeys(json.NewDecoder(bytes.NewReader(args)), 0, nil); err != nil {
		return err
	}
	var rs *jsonschema.Resolved
	var err error
	rules := def.argumentRules()
	if rules != nil && bytes.Equal(rules.schema, def.Schema) {
		rs, err = rules.resolve()
	} else {
		rs, err = ResolveToolSchema(def)
	}
	if err != nil {
		return err
	}
	// Check the model's directory before schema validation so an explicitly
	// empty cwd also gets the same actionable hint. Never repair the path or
	// reinterpret a denial from authorization, the runner or the host API.
	if modelProposal && def.Ref == builtins["exec_command"].def.Ref {
		if v, supplied := value["cwd"]; supplied {
			cwd, _ := v.(string)
			if !validCommandCWD(cwd) {
				return &argumentError{cause: ErrDenied, code: "invalid_cwd", field: "cwd", hint: "The command did not run. Invalid working directory."}
			}
		}
	}
	if err := rs.Validate(value); err != nil {
		return schemaArgumentError(fmt.Errorf("%w: %s arguments: %v", ErrInvalid, def.Ref.Name, err), rs.Schema(), value)
	}
	if _, present := value["approval_timeout_ms"]; present {
		var opt struct {
			Timeout int64 `json:"approval_timeout_ms"`
		}
		if rules != nil && (json.Unmarshal(args, &opt) != nil || opt.Timeout <= 0 || opt.Timeout > 2147483647) {
			return &argumentError{cause: ErrInvalid, code: "invalid_value", field: "approval_timeout_ms", hint: "Use a positive whole number of milliseconds or omit the approval timeout."}
		}
	}
	if rules != nil && rules.Check != nil {
		if field, hint := rules.Check(value); hint != "" {
			return &argumentError{cause: ErrInvalid, code: "invalid_value", field: field, hint: hint}
		}
	}
	switch def.Ref.Name {
	case "exec_command":
		var cmd commandArgs
		if json.Unmarshal(args, &cmd) != nil || (len(cmd.Argv) == 0 && strings.TrimSpace(cmd.Command) == "") || (len(cmd.Argv) > 0 && strings.TrimSpace(cmd.Argv[0]) == "") {
			return &argumentError{cause: ErrInvalid, code: "invalid_value", hint: "Supply a non-blank command or a non-blank executable in argv[0]."}
		}
		if cmd.SandboxPermissions != "" && !justificationText.MatchString(cmd.Justification) {
			return &argumentError{cause: ErrInvalid, code: "invalid_value", field: "justification", hint: "Provide a justification containing letters or numbers."}
		}
		if cmd.CWD != "" && !validCommandCWD(cmd.CWD) {
			return ErrDenied
		}
	case "job_input":
		id, _ := value["job_id"].(string)
		if strings.TrimSpace(id) == "" || strings.ContainsRune(id, 0) {
			return &argumentError{cause: ErrInvalid, code: "invalid_value", field: "job_id", hint: "Provide a non-blank job_id without null characters."}
		}
	}
	return nil
}

// JSON was checked above. Reject ambiguous input before a host callback and
// an executor using a different decoder could disagree on its meaning.
func uniqueToolKeys(dec *json.Decoder, depth int) bool {
	return checkToolKeys(dec, depth, nil)
}

func checkToolKeys(dec *json.Decoder, depth int, accept func(int, string) bool) bool {
	return validateToolKeys(dec, depth, accept) == nil
}

func validateToolKeys(dec *json.Decoder, depth int, accept func(int, string) bool) error {
	if depth > 64 {
		return &argumentError{cause: fmt.Errorf("%w: excessive JSON depth", ErrInvalid), code: "invalid_value", hint: "Use at most 64 levels of nesting."}
	}
	t, err := dec.Token()
	if err != nil {
		return ErrInvalid
	}
	delim, isContainer := t.(json.Delim)
	if !isContainer {
		return nil
	}
	var seen map[string]bool
	if delim == '{' {
		seen = make(map[string]bool)
	}
	for dec.More() {
		if seen != nil {
			token, err := dec.Token()
			key, ok := token.(string)
			if err != nil || !ok || accept != nil && !accept(depth, key) {
				return ErrInvalid
			}
			if seen[key] {
				return &argumentError{cause: fmt.Errorf("%w: duplicate key", ErrInvalid), code: "duplicate_keys", hint: "Use unique keys within each JSON object."}
			}
			seen[key] = true
		}
		if err := validateToolKeys(dec, depth+1, accept); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	if err != nil {
		return ErrInvalid
	}
	return nil
}

type builtinSpec struct {
	def      ToolDef
	deferred bool
	managed  bool
	writes   bool
}

var justificationText = regexp.MustCompile(`[\p{L}\p{N}]`)
var builtins = builtinCatalog()

func builtinRevision(schema []byte) string {
	sum := sha256.Sum256(schema)
	return fmt.Sprintf("s%x", sum[:12])
}

func BuiltinTool(name string) (ToolDef, bool) {
	spec, ok := builtins[name]
	def := spec.def
	def.Schema = bytes.Clone(def.Schema)
	return def, ok
}

const escalationGuidance = " Only request require_escalated for necessary outside access. Check prior effects first. Never escalate or retry automatically."

// CommandToolForMode narrows the model schema. Hosts must separately hide
// unavailable commands and authorize every call before dispatch.
func CommandToolForMode(def ToolDef, mode AccessMode, runner Runner) ToolDef {
	if def.Ref.Name != "exec_command" || mode == WorkspaceWrite && SupportsWorkspaceCommands(runner) {
		return def
	}
	var schema map[string]any
	if json.Unmarshal(def.Schema, &schema) != nil {
		return def
	}
	props, _ := schema["properties"].(map[string]any)
	delete(props, "sandbox_permissions")
	delete(props, "justification")
	delete(schema, "dependentRequired")
	delete(schema, "if")
	delete(schema, "then")
	def.Description = strings.TrimSuffix(def.Description, escalationGuidance)
	def.Schema = raw(schema)
	return def
}

func DefaultTool(name string) bool { return !builtins[name].deferred }

func ManagedTool(name string) bool { return builtins[name].managed }

func WriteTool(name string) bool { return builtins[name].writes }

// Keep execution classification and the schema shown to the model together.
func builtinCatalog() map[string]builtinSpec {
	type fields = map[string]any
	object := func(props fields, required ...string) fields {
		schema := fields{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	exclusive := func(schema fields, a, b string) fields {
		schema["oneOf"] = []fields{{"required": []string{a}}, {"required": []string{b}}}
		return schema
	}
	enum := func(v ...string) fields { return fields{"type": "string", "enum": v} }
	str := fields{"type": "string", "minLength": 1}
	content := fields{"type": "string"}
	flag := fields{"type": "boolean"}
	natural := fields{"type": "integer", "minimum": 0}
	positive := fields{"type": "integer", "minimum": 1}
	list := fields{"type": "array", "items": str}
	catalog := map[string]builtinSpec{}
	type category int
	const (
		localRead category = iota
		localWrite
		managed
		managedWrite
	)
	add := func(name string, kind category, deferred bool, desc string, schema fields) {
		if name == "read_file" || name == "read_image" {
			schema["properties"].(fields)["justification"] = fields{"type": "string", "minLength": 1, "maxLength": 512, "description": "Why this external file is needed."}
		}
		if (kind == localRead || kind == localWrite) && name != "exec_command" {
			desc += localPathGuidance
		}
		var rules ToolRules
		switch name {
		case "result_read", "tool_search", "skill_list", "skill_search", "skill_load",
			"ask_user", "list_dir", "glob", "grep", "job_list":
			rules.HideApprovalTimeout = true
		}
		def, err := DefineTool(name, desc, schema, rules)
		if err != nil {
			panic(err)
		}
		catalog[name] = builtinSpec{
			def:      def,
			deferred: deferred, managed: kind == managed || kind == managedWrite, writes: kind == localWrite || kind == managedWrite,
		}
	}
	// Several fields share a validation shape. Keep their instructions local.
	describe := func(shape fields, text string) fields {
		p := maps.Clone(shape)
		p["description"] = text
		return p
	}
	file := describe(str, "Workspace-relative file path.")
	dir := describe(str, "Directory. Defaults to the workspace root.")
	cursor := describe(content, "Pass next with all other arguments unchanged.")
	start := describe(positive, "First line, starting at 1.")
	end := describe(positive, "Last line, inclusive.")
	baseline := describe(str, "Whole-file revision.")
	job := describe(str, "ID from exec_command or job_list.")
	exclude := describe(list, "Globs to skip by relative path or name.")

	add("list_dir", localRead, false, "List files and directories, including those skipped by search.", object(fields{
		"path":   dir,
		"depth":  describe(fields{"type": "integer", "minimum": 1, "maximum": 32}, "Levels to list. Defaults to 1."),
		"cursor": cursor}))
	add("read_file", localRead, false, "Read UTF-8 before editing. Continue with next_start as start, or next as cursor for a split line. Never overwrite from a partial read.", object(fields{
		"path": file, "start": start, "end": end, "cursor": cursor}, "path"))
	add("read_image", localRead, false, "View an image or a crop as PNG.", object(fields{
		"path": file, "region": describe(fields{"type": "array", "items": natural, "minItems": 4, "maxItems": 4}, "[x, y, width, height] in pixels from the top left.")}, "path"))
	add("glob", localRead, false, "Find files by name or relative path. Use grep for contents.", object(fields{
		"path":    dir,
		"pattern": describe(str, "Glob such as **/*_test.go. ** spans zero or more directories."),
		"exclude": exclude, "cursor": cursor}, "pattern"))
	add("grep", localRead, false, "Search lines in a file or directory. Use read_file for exact text before editing.", object(fields{
		"pattern":     describe(str, "Go regular expression. Escape special characters for literal text."),
		"path":        describe(str, "File or directory. Defaults to the workspace root."),
		"include":     describe(str, "File glob such as *.go."),
		"exclude":     exclude,
		"context":     describe(fields{"type": "integer", "minimum": 0, "maximum": 20}, "Lines on each side of a match."),
		"ignore_case": describe(flag, "Match any letter case."),
		"cursor":      cursor}, "pattern"))
	add("write_file", localWrite, false, "Create or fully replace a file. Read existing files first. Prefer edit_file for small changes.", object(fields{
		"path": file, "content": describe(content, "Complete text including the final newline, if any."),
		"expected_version": describe(str, "Whole-file revision or absent.")}, "path", "content", "expected_version"))
	edits := fields{"type": "array", "minItems": 1, "items": object(fields{
		"old":         describe(str, "Literal text with indentation and enough context to match once."),
		"new":         describe(content, "Replacement text. Empty deletes the match."),
		"replace_all": describe(flag, "Replace every match. Otherwise exactly one must match.")}, "old", "new")}
	add("edit_file", localWrite, false, "Read first. Apply replacements in order. On conflict, reread and adjust the edit.", object(fields{
		"path": file, "baseline": baseline, "edits": describe(edits, "Each edit sees earlier changes.")}, "path", "edits"))
	add("apply_patch", localWrite, false, "Update existing already-read files only (use write_file to create, delete_path to delete, move_path to rename). Give each @@ hunk unique verbatim context (no line numbers after @@). Reread on conflict.", exclusive(object(fields{
		"patch_ref": describe(str, "Authorized patch artifact instead of inline text."),
		"patch":     describe(str, "*** Begin Patch to *** End Patch. Use *** Update File: path and @@ hunks. Prefix lines with space, - or +. Use *** End of File to anchor at EOF."),
		"baselines": describe(fields{"type": "object", "minProperties": 1, "additionalProperties": str}, "Whole-file revisions by target path.")}, "baselines"), "patch_ref", "patch"))
	add("move_path", localWrite, true, "Move or rename one workspace file.", object(fields{
		"from": describe(str, "Source file."), "to": describe(str, "Destination file."),
		"overwrite": describe(flag, "Replace the destination only if authorized.")}, "from", "to"))
	add("delete_path", localWrite, true, "Permanently delete one file. Read and confirm the target first.", object(fields{
		"path": file, "expected_version": baseline}, "path", "expected_version"))
	add("edit_notebook", localWrite, true, "Read the notebook, then replace one cell's source. Saved outputs remain unchanged.", object(fields{
		"path": file, "cell_id": describe(str, "Cell ID, independent of position."),
		"action":  describe(enum("replace"), "Replace the source."),
		"content": describe(content, "Full cell source."), "baseline": baseline}, "path", "cell_id", "action", "content"))
	argument := fields{"type": "string", "minLength": 1, "pattern": `^[^\x00]+$`}
	command := object(fields{
		"argv":                describe(fields{"type": "array", "minItems": 1, "items": argument}, "Program and literal arguments. No shell."),
		"command":             describe(argument, "Script text. Omit argv."),
		"shell":               describe(enum("none", "bash", "sh", "powershell", "pwsh", "git-bash", "wsl"), "Required for scripts. Omit for argv."),
		"cwd":                 describe(argument, "Workspace-relative directory."),
		"timeout_ms":          describe(fields{"type": "integer", "minimum": 1, "maximum": 300000, "default": 30000}, "Execution limit in ms."),
		"wait_ms":             describe(fields{"type": "integer", "minimum": 0, "maximum": 300000, "default": 10000}, "Wait in ms before returning a running job."),
		"tty":                 describe(flag, "Enable interactive job_input."),
		"background":          describe(flag, "Return a job_id immediately."),
		"parallel":            describe(flag, "True for independent foreground commands, false to run alone. Omit for automatic scheduling."),
		"sandbox_permissions": describe(enum("require_escalated"), "Request one-time approval outside the sandbox. Foreground only, no TTY."),
		"justification":       describe(argument, "Why sandbox_permissions is needed. Supply both together.")})
	command["dependentRequired"] = fields{"sandbox_permissions": []string{"justification"}, "justification": []string{"sandbox_permissions"}}
	command["if"] = fields{"required": []string{"sandbox_permissions"}}
	command["then"] = fields{"properties": fields{"background": fields{"const": false}, "tty": fields{"const": false}}}
	command["oneOf"] = []fields{
		{"required": []string{"argv"}, "not": fields{"required": []string{"command"}}, "properties": fields{"shell": enum("none")}},
		{"required": []string{"command", "shell"}, "not": fields{"required": []string{"argv"}}, "properties": fields{"shell": enum("bash", "sh", "powershell", "pwsh", "git-bash", "wsl")}},
	}
	add("exec_command", localWrite, false, "Run command or argv. A nonzero exit_code means failure."+escalationGuidance, command)
	add("job_input", managedWrite, false, "Send input to an interactive job.", object(fields{
		"job_id": job, "chars": describe(argument, "Literal input including any newline.")}, "job_id", "chars"))
	add("job_list", managed, false, "List visible jobs and their last known states.", object(fields{
		"state": describe(str, "Filter by exact state.")}))
	add("job_output", managed, false, "Read job output until a final state. Check exit_code.", object(fields{
		"job_id": job, "cursor": describe(natural, "Cursor from the previous read."),
		"wait_ms": describe(natural, "Wait up to 300000 ms.")}, "job_id"))
	add("job_stop", managed, false, "Request cancellation. Confirm the final state after StopRequested.", object(fields{
		"job_id": job, "reason": describe(str, "Reason to stop.")}, "job_id", "reason"))
	add("result_read", managed, false, "Read truncated output. Follow next_offset until absent.", object(fields{
		"result_id": describe(str, "ID from the truncated response."),
		"offset":    describe(natural, "UTF-8 byte offset, starting at 0."),
		"limit":     describe(fields{"type": "integer", "minimum": 4, "maximum": 8192}, "Byte limit. Defaults to 4096.")}, "result_id"))
	add("skill_list", managed, true, "List available skills.", object(fields{
		"source": describe(str, "Namespace prefix.")}))
	add("skill_search", managed, true, "Find a skill by text.", object(fields{
		"query": describe(str, "Match names or descriptions.")}, "query"))
	add("skill_load", managed, false, "Load instructions for later turns. Permissions stay unchanged.", object(fields{
		"name": describe(str, "Exact skill name."), "args": describe(fields{"type": "object"}, "Input data returned with the skill.")}, "name"))
	add("tool_search", managed, false, "Search first, then select one result separately. Wait for its definition before use.", exclusive(object(fields{
		"query":  describe(str, "Search names and descriptions, ignoring case."),
		"select": describe(object(fields{"name": describe(str, "Returned name."), "version": describe(str, "Returned version.")}, "name", "version"), "Load one result. Omit query.")}), "query", "select"))
	add("ask_user", managed, false, "Ask for a decision only the user can make. Replies cannot grant permissions.", object(fields{
		"question": describe(str, "Decision and its impact."),
		"choices":  describe(list, "Distinct answers."),
		"blocking": describe(flag, "Wait by default. False only notifies.")}, "question"))
	return catalog
}
