package app

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type toolDescriptionModel struct{ core.ModelFunc }

func (toolDescriptionModel) SupportsVision() bool { return true }

// Measure the actual request, including role names, nested properties and any
// runner-specific guidance. Schema keys, enum values and prompts are excluded.
func TestModelToolDescriptions(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	tools := toolset.Coding().With(toolset.Jobs, toolset.ResultRead, toolset.Tasks, toolset.Delegation, toolset.Discovery, toolset.Questions)
	e := mustOpen(t, Config{Root: t.TempDir(), Mode: core.WorkspaceWrite, Toolset: tools,
		Model: toolDescriptionModel{calls.generate}, Runner: &desktopShellRunner{shell: "git-bash"}})
	run, turn := startAgentRun(t, ctx, e, calls)
	type count struct{ chars, words int }
	var descriptions, parameters count
	add := func(c *count, s string) {
		c.chars += utf8.RuneCountInString(s)
		c.words += len(strings.Fields(s))
	}
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, value := range x {
				if s, ok := value.(string); k == "description" && ok {
					add(&parameters, s)
				} else {
					visit(value)
				}
			}
		case []any:
			for _, item := range x {
				visit(item)
			}
		}
	}
	var names []string
	for _, def := range turn.req.Tools {
		names = append(names, def.Ref.Name)
		add(&descriptions, def.Description)
		var schema map[string]any
		if err := json.Unmarshal(def.Schema, &schema); err != nil {
			t.Fatal(err)
		}
		visit(schema)
		switch def.Ref.Name {
		case "grep", "read_file", "edit_file", "apply_patch", "exec_command", "agent_spawn":
			t.Logf("%s: %s", def.Ref.Name, def.Description)
			props := schema["properties"].(map[string]any)
			if def.Ref.Name == "edit_file" {
				props = props["edits"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
			}
			for _, name := range []string{"path", "pattern", "cursor", "old", "replace_all", "patch", "patch_ref", "argv", "shell", "artifact_refs", "files"} {
				if prop, ok := props[name].(map[string]any); ok {
					t.Logf("  %s: %s", name, prop["description"])
				}
			}
		}
	}
	slices.Sort(names)
	want := tools.Without("agent_list", "agent_models", "agent_handoff").Names()
	if !slices.Equal(names, want) {
		t.Fatalf("model tools %v, want %v", names, want)
	}
	t.Logf("%d tools %v: descriptions %+v, parameters %+v, total %d chars %d words", len(names), names, descriptions, parameters, descriptions.chars+parameters.chars, descriptions.words+parameters.words)
	turn.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}
