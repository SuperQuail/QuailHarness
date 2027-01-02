package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/superquail/quailharness/core/toolset"
)

func builtinRefForTest(t *testing.T, name string) ToolRef {
	t.Helper()
	d, ok := BuiltinTool(name)
	if !ok {
		t.Fatalf("missing built-in tool %q", name)
	}
	return d.Ref
}

func echoToolForTest() ToolDef {
	return ToolDef{Ref: ToolRef{"echo", "1"}, Description: "Echo text", Schema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`)}
}

func echoHandlerForTest(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	return args, nil
}

func TestToolRegistrySnapshots(t *testing.T) {
	reg := NewToolRegistry()
	def := echoToolForTest()
	if err := reg.Register(def, echoHandlerForTest); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(def, echoHandlerForTest); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	def.Schema[0] = '!'
	defs, handlers := reg.Snapshot()
	if len(defs) != 1 || handlers[def.Ref] == nil || !json.Valid(defs[0].Schema) {
		t.Fatal("corrupt catalog")
	}
	defs[0].Schema[0] = '!'
	delete(handlers, def.Ref)
	defs, handlers = reg.Snapshot()
	if !json.Valid(defs[0].Schema) || handlers[def.Ref] == nil {
		t.Fatal("shared catalog")
	}
	for _, schema := range []string{`{}`, `{"type":"string"}`, `{"type":"object","properties":{"p":{"$ref":"https://invalid.example/schema"}}}`} {
		bad := echoToolForTest()
		bad.Ref.Version = "2"
		bad.Schema = json.RawMessage(schema)
		if err := reg.Register(bad, echoHandlerForTest); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", schema, err)
		}
	}
	reserved, _ := BuiltinTool("read_file")
	if err := reg.Register(reserved, echoHandlerForTest); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
}

func TestBuiltinCatalog(t *testing.T) {
	all := toolset.Coding().With(toolset.FileOps, toolset.Jobs, toolset.ResultRead, toolset.Skills, toolset.Discovery, toolset.Questions)
	if len(builtins) != 22 || len(builtins) != len(all.Names()) {
		t.Fatalf("got %d entries for %d tools", len(builtins), len(all.Names()))
	}
	// Check Core-owned copy only. Custom tools can use the host's language.
	checkDescription := func(path, text string) {
		if !strings.ContainsFunc(text, unicode.IsLetter) || strings.ContainsFunc(text, func(r rune) bool {
			return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r)
		}) {
			t.Errorf("%s needs an English description, got %q", path, text)
		}
	}
	var checkProperties func(string, *jsonschema.Schema)
	checkProperties = func(path string, schema *jsonschema.Schema) {
		for key, child := range schema.Properties {
			checkDescription(path+"."+key, child.Description)
			checkProperties(path+"."+key, child)
		}
		if schema.Items != nil {
			checkProperties(path+"[]", schema.Items)
		}
	}
	var defaults []string
	for _, name := range all.Names() {
		def, ok := BuiltinTool(name)
		wantVersion := builtinRevision(def.Schema)
		if builtinRevision(append(slices.Clone(def.Schema), ' ')) == wantVersion {
			t.Fatal("schema change kept its revision", name)
		}
		if !ok || def.Ref.Name != name || def.Ref.Version != wantVersion || def.Description == "" {
			t.Fatal(name)
		}
		checkDescription(name, def.Description)
		if resolved, err := ResolveToolSchema(def); err != nil {
			t.Error(err)
		} else {
			checkProperties(name, resolved.Schema())
		}
		if DefaultTool(name) {
			defaults = append(defaults, name)
		}
		def.Schema[0] = '!'
		other, _ := BuiltinTool(name)
		if !json.Valid(other.Schema) {
			t.Fatal("shared schema", name)
		}
	}
	if len(defaults) != 17 || slices.Contains(defaults, "skill_search") || !ManagedTool("skill_search") || WriteTool("skill_search") || !WriteTool("exec_command") {
		t.Fatal(defaults)
	}
}

func TestStandalonePatchPrompt(t *testing.T) {
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		if len(req.Tools) != 1 || req.Tools[0].Ref.Name != "apply_patch" {
			t.Fatalf("unexpected tools: %v", req.Tools)
		}
		patch := req.Tools[0]
		if strings.Contains(patch.Description, "patch_ref") || strings.Contains(string(patch.Schema), "patch_ref") {
			t.Fatalf("local patch tool advertises artifact references: %s %s", patch.Description, patch.Schema)
		}
		if err := ValidateToolArgs(patch, json.RawMessage(`{"patch":"inline"}`)); err != nil {
			t.Fatal(err)
		}
		if err := ValidateToolArgs(patch, json.RawMessage(`{"patch":"inline","baselines":{"a":"v1"}}`)); err == nil {
			t.Fatal("model supplied an internal precondition")
		}
		return Reply{Text: "ok"}, nil
	})
	agent, err := NewAgent(AgentConfig{Model: model, Root: t.TempDir(), Mode: WorkspaceWrite, Toolset: toolset.Only("apply_patch")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Run(t.Context(), "Check the available tools."); err != nil {
		t.Fatal(err)
	}
	managed, _ := BuiltinTool("apply_patch")
	if err := ValidateToolArgs(managed, json.RawMessage(`{"patch_ref":"artifact/a","baselines":{"a":"v1"}}`)); err != nil {
		t.Fatalf("standalone mode changed the shared tool: %v", err)
	}
}

func TestBuiltinSchemaValidation(t *testing.T) {
	for _, tt := range []struct {
		name, args string
		valid      bool
	}{
		{"tool_search", `{"query":"read"}`, true},
		{"tool_search", `{"select":{"name":"read_file","version":"1"}}`, true},
		{"tool_search", `{"query":"x","select":{"name":"x","version":"1"}}`, false},
		{"read_file", `{"path":"foo","cursor":"next"}`, true},
		{"grep", `{"pattern":"token","path":"a.go","include":"*.go","exclude":["generated"],"context":2,"ignore_case":true,"cursor":"1"}`, true},
		{"grep", `{"pattern":"token","root":"."}`, false},
		{"grep", `{"pattern":"token","include":["*.go"]}`, false},
		{"grep", `{"pattern":"token","exclude":"*.go"}`, false},
		{"glob", `{"pattern":"**/*.go","path":"src"}`, true},
		{"glob", `{"pattern":"**/*.go","root":"src"}`, false},
		{"edit_file", `{"path":"a","edits":[{"old":"x","new":"y","replace_all":true}]}`, true},
		{"edit_file", `{"path":"a","edits":[{"old":"x","new":"y","replace_all":"true"}]}`, false},
		{"read_file", `{"path":"foo","start":-1}`, false},
		{"read_file", `{"path":"secret","path":"ok"}`, false},
		{"exec_command", `{"argv":["go","test"],"shell":"sh"}`, false},
		{"exec_command", `{"argv":[]}`, false},
	} {
		def, _ := BuiltinTool(tt.name)
		err := ValidateToolArgs(def, json.RawMessage(tt.args))
		if (err == nil) != tt.valid {
			t.Errorf("%s %s: %v", tt.name, tt.args, err)
		}
	}
}
