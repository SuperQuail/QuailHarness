package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestAppCatalogRevisions(t *testing.T) {
	all := toolset.Of(toolset.Todo, toolset.Tasks, toolset.Delegation, toolset.ChildReport, toolset.MemoryRead, toolset.MemoryWrite, toolset.ArtifactRead, toolset.ArtifactPublish)
	// Keep existing catalog revisions frozen. A change affects persisted sessions.
	versions := map[string]string{
		"agent_progress": "sce96faddc1a58635db06f56b",
		"agent_handoff":  "s480e4a3266bf5e287cd398a4", "agent_interrupt": "s586be52568ac7358a102874c",
		"agent_list": "s17743ecfda3b8fa6607e6d41", "agent_models": "s95826b247fb09495604de31f",
		"agent_result": "s80172a21473c46de61b22b21",
		"agent_send":   "sb5848593f74546662cdb7d92", "agent_spawn": "s90717662cd1f47fbf9e3c54b",
		"agent_wait": "se5a30479d30085da7c5bc27f", "artifact_list": "s5b30c03b6d21012262d5f9c9",
		"artifact_publish": "s4b024b6c4489c96baeebb173", "artifact_read": "s3a94c7f43be2b2c0d37ecaed",
		"memory_forget": "s67725db50d6ace763c1dab45", "memory_read": "s3fd968748ff4a2775ea0d65e",
		"memory_save": "s7f1201592e9d94db5b76b3d4", "memory_search": "s2e8b0652b47f5c7282defade",
		"memory_update": "see041c1bf5eb8d121d6a6c28", "task_create": "sa94dc4e7fb9907dcce4b62f1",
		"task_list": "s712159729eed7b541a74a8ee", "task_update": "scacc6c7944dbe2b9f1e6c09f",
		"todo_list": "s9236b6d0ea85cff7e9efc2c7", "todo_write": "sb99535cc6f3655a40b1b37b9",
	}
	if len(all.Names()) != len(versions) {
		t.Fatal(all.Names())
	}
	check := func(path, text string) {
		if !strings.ContainsFunc(text, unicode.IsLetter) || strings.ContainsFunc(text, func(r rune) bool { return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) }) {
			t.Errorf("%s needs an English description: %s", path, text)
		}
	}
	var properties func(string, *jsonschema.Schema)
	properties = func(path string, s *jsonschema.Schema) {
		for key, prop := range s.Properties {
			check(path+"."+key, prop.Description)
			properties(path+"."+key, prop)
		}
		if s.Items != nil {
			properties(path+"[]", s.Items)
		}
	}
	for _, name := range all.Names() {
		def, ok := BuiltinTool(name)
		if !ok || def.Ref.Name != name || def.Ref.Version != versions[name] || def.Ref.Version != "s"+digest(def.Schema)[:24] {
			t.Errorf("%s revision %s, want %s", name, def.Ref.Version, versions[name])
		}
		check(name, def.Description)
		resolved, err := core.ResolveToolSchema(def)
		if err != nil {
			t.Fatal(name, err)
		}
		properties(name, resolved.Schema())
		def.Schema[0] = '!'
		other, _ := BuiltinTool(name)
		if !json.Valid(other.Schema) {
			t.Fatal("shared schema", name)
		}
		if appTools[name].run == nil {
			t.Errorf("%s has no App handler", name)
		}
		initial := slices.Contains([]string{"todo_list", "todo_write", "task_create", "task_list", "task_update", "agent_spawn", "agent_send", "agent_wait", "agent_interrupt", "agent_progress", "agent_result"}, name)
		write := slices.Contains([]string{"memory_save", "memory_update", "memory_forget", "artifact_publish"}, name)
		call := core.ToolCall{Tool: def.Ref}
		if DefaultTool(name) != initial || WriteTool(name) != write || effectful(call) != write {
			t.Errorf("unexpected classification for %s", name)
		}
		for _, mode := range []core.AccessMode{core.ReadOnly, core.WorkspaceWrite, core.AutoApprove, core.FullAccess} {
			want := "allow"
			if mode == core.AutoApprove {
				want = core.VerdictReview
			}
			if mode == core.ReadOnly && write {
				want = "deny"
			}
			d, err := (taskRow{}).authorize(t.Context(), core.ToolContext{Mode: mode, Call: call}, nil, nil)
			if err != nil || d.Verdict != want {
				t.Errorf("%s in %s got %v %v, want %s", name, mode, d, err, want)
			}
		}
	}
}

func TestAppBuiltinSchemaValidation(t *testing.T) {
	for _, tt := range []struct {
		name, args string
		valid      bool
	}{
		{"task_create", `{"objective":"inspect"}`, true},
		{"task_create", `{}`, false},
		{"task_update", `{"task_id":"task","expected_version":0,"progress":"check"}`, false},
		{"memory_save", `{"text":"preference","sources":["message"]}`, true},
		{"memory_save", `{"text":"missing source"}`, false},
		{"memory_update", `{"memory_id":"entry","expected_version":1.5,"text":"edit"}`, false},
		{"agent_spawn", `{"task":"inspect"}`, true},
		{"agent_spawn", `{"task":"inspect","artifact_refs":["a@v1"],"files":["src/main.go","docs\\intro.md"],"isolation":"read_only"}`, true},
		{"agent_spawn", `{"task":"inspect","refs":["a"]}`, false},
		{"agent_spawn", `{"task":"inspect","artifact_refs":["src/main.go"]}`, false},
		{"agent_spawn", `{"task":"inspect","isolation":"isolated"}`, false},
		{"agent_send", `{"instance_id":"a","text":"more","artifact_refs":["a@v1"]}`, true},
		{"agent_send", `{"instance_id":"a","text":"more","refs":["a"]}`, false},
		{"agent_spawn", `{"task":"inspect","model_id":"self"}`, false},
		{"agent_result", `{"summary":"ok","instance_id":"a1"}`, false},
		{"agent_wait", `{"instance_ids":["a"],"cursor":0,"timeout_ms":0}`, true},
		{"artifact_publish", `{"path":"result.md","scope":"project"}`, true},
		{"artifact_publish", `{"name":"result.md","text":"report"}`, true},
		{"artifact_publish", `{"path":"result.md","text":"report"}`, false},
	} {
		def, ok := BuiltinTool(tt.name)
		if !ok {
			t.Fatal(tt.name)
		}
		err := ValidateToolArgs(def, json.RawMessage(tt.args))
		if (err == nil) != tt.valid {
			t.Errorf("%s %s: %v", tt.name, tt.args, err)
		}
	}
}

func TestAppRejectsToolNameTakeover(t *testing.T) {
	for _, name := range []string{"task_list", "agent_spawn", "memory_save", "artifact_read", "git_status", "git_diff"} {
		t.Run(name, func(t *testing.T) {
			reg := core.NewToolRegistry()
			def := echoToolForTest()
			def.Ref.Name = name
			if err := reg.Register(def, echoHandlerForTest); err != nil {
				t.Fatalf("standalone registry reserved an App name: %v", err)
			}
			for _, set := range []toolset.Set{{}, toolset.None(), toolset.Coordinator()} {
				e, err := Open(t.Context(), Config{Toolset: set, Tools: reg})
				if e != nil {
					e.Close()
				}
				if !errors.Is(err, core.ErrConflict) || !strings.Contains(err.Error(), name) {
					t.Errorf("Open with %v accepted or misreported %s: %v", set.Names(), name, err)
				}
			}
		})
	}
}

type noToolCatalogModel struct{ core.ModelFunc }

func (noToolCatalogModel) SupportsTools() bool { return false }

type textCatalogModel struct{ core.ModelFunc }

func (textCatalogModel) Capabilities() []string { return []string{"stream"} }

func TestAppToolCatalogRespectsModel(t *testing.T) {
	for _, test := range []struct {
		name  string
		model func(core.ModelFunc) core.LanguageModel
	}{
		{"SupportsTools", func(f core.ModelFunc) core.LanguageModel { return noToolCatalogModel{f} }},
		{"Capabilities", func(f core.ModelFunc) core.LanguageModel { return textCatalogModel{f} }},
	} {
		t.Run(test.name, func(t *testing.T) { testTextOnlyCatalog(t, test.model) })
	}
}

func testTextOnlyCatalog(t *testing.T, wrap func(core.ModelFunc) core.LanguageModel) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: wrap(calls.generate), Toolset: toolset.Coordinator().With(toolset.MemoryRead)})
	run, turn := startAgentRun(t, ctx, e, calls)
	if len(turn.req.Tools) != 0 || strings.Contains(string(raw(turn.req.Instructions)), "agent_spawn") {
		t.Errorf("no-tool model received definitions or a delegation prompt: %v", len(turn.req.Tools))
	}
	if defs, err := e.Tools().Search(ctx, run.TaskID, ""); err != nil || len(defs) != 0 {
		t.Errorf("no-tool model can discover %d tools: %v", len(defs), err)
	}
	reader, ok := BuiltinTool("memory_search")
	if !ok {
		t.Fatal("missing deferred memory_search definition")
	}
	if _, err := e.Tools().Load(ctx, run.TaskID, reader.Ref); !errors.Is(err, core.ErrDenied) {
		t.Errorf("no-tool model loaded a known deferred tool: %v", err)
	}
	turn.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}

func TestAppToolSelectionAndExecution(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	all := toolset.Coordinator().With(toolset.ChildReport, toolset.MemoryRead, toolset.MemoryWrite, toolset.ArtifactRead, toolset.ArtifactPublish)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Mode: core.WorkspaceWrite, Toolset: all})
	s := mustCreate(t, e, SessionConfig{Mode: core.ReadOnly, MainToolset: all.Without("agent_spawn", "memory_read")})
	run, err := s.Send(ctx, "check")
	if err != nil {
		t.Fatal(err)
	}
	turn := calls.next(t, ctx, false)
	if strings.Contains(string(raw(turn.req.Instructions)), "agent_spawn") {
		t.Fatal("instructions suggest a tool removed from the main task")
	}
	defs, err := e.Tools().Search(ctx, run.TaskID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent_result", "agent_spawn", "memory_read", "memory_save", "memory_update", "memory_forget", "artifact_publish"} {
		ref := resourceCall(name, nil).Tool
		if slices.ContainsFunc(defs, func(def core.ToolDef) bool { return def.Ref == ref }) {
			t.Errorf("unauthorized candidate %s", name)
		}
		if _, err := e.Tools().Load(ctx, run.TaskID, ref); !errors.Is(err, core.ErrDenied) {
			t.Errorf("loaded %s: %v", name, err)
		}
	}
	turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("create", "task_create", `{"objective":"check"}`)}}
	turn = calls.next(t, ctx, false)
	last := turn.req.Messages[len(turn.req.Messages)-1]
	if last.Role != "tool" || !strings.Contains(last.Text, "task_id") {
		t.Fatalf("missing task_create result: %s", last.Text)
	}
	for _, name := range []string{"memory_search", "artifact_list"} {
		ref := resourceCall(name, nil).Tool
		if slices.ContainsFunc(turn.req.Tools, func(d core.ToolDef) bool { return d.Ref == ref }) {
			t.Fatalf("early load of %s", name)
		}
		turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("load-"+name, "tool_search", string(raw(map[string]any{"select": map[string]string{"name": ref.Name, "version": ref.Version}})))}}
		turn = calls.next(t, ctx, false)
		if !slices.ContainsFunc(turn.req.Tools, func(d core.ToolDef) bool { return d.Ref == ref }) {
			t.Fatalf("missing loaded definition for %s", name)
		}
		args := `{}`
		if name == "memory_search" {
			args = `{"query":"anything"}`
		}
		turn.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("query-"+name, name, args)}}
		turn = calls.next(t, ctx, false)
		last = turn.req.Messages[len(turn.req.Messages)-1]
		if last.Role != "tool" || last.Text != "[]" {
			t.Fatalf("%s result: %s", name, last.Text)
		}
	}
	turn.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}

func TestAppProposalPrivateChecksBeforeEffects(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Toolset: toolset.Coordinator()})
	run, turn := startAgentRun(t, ctx, e, calls)
	turn.answer <- core.Reply{Calls: []core.ProposedCall{
		callForTest("one", "task_create", `{"objective":"must not run"}`),
		callForTest("two", "agent_spawn", `{"task":"check","files":["../outside"]}`),
		callForTest("three", "agent_send", `{"instance_id":"x","text":"ignored","artifact_refs":["private/file"]}`),
	}}
	turn = calls.next(t, ctx, false)
	body := string(raw(turn.req.Messages))
	for _, token := range []string{"batch_skipped", "invalid_arguments", "invalid_value", "files", "artifact_refs"} {
		if !strings.Contains(body, token) {
			t.Errorf("missing correction %q", token)
		}
	}
	if rows, err := list[callRow](ctx, e, "tool_calls"); err != nil || len(rows) != 0 {
		t.Fatal("invalid batch reached dispatch", rows, err)
	}
	turn.answer <- core.Reply{Text: "done"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}

func TestCoreHasNoAppToolSemantics(t *testing.T) {
	for _, name := range []string{"task_create", "agent_spawn", "agent_wait", "memory_save", "artifact_read", "artifact_publish"} {
		if _, found := core.BuiltinTool(name); found || core.ManagedTool(name) || core.WriteTool(name) {
			t.Errorf("Core owns %s", name)
		}
	}
	reg := core.NewToolRegistry()
	def := core.ToolDef{Ref: core.ToolRef{Name: "agent_spawn", Version: "other"}, Description: "Receive opaque labels.", Schema: json.RawMessage(`{"type":"object"}`)}
	if err := reg.Register(def, echoHandlerForTest); err != nil {
		t.Fatal(err)
	}
	step := 0
	m := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		step++
		if step == 1 {
			return core.Reply{Calls: []core.ProposedCall{callForTest("one", def.Ref.Name, `{"files":["../label"]}`)}}, nil
		}
		if !strings.Contains(req.Messages[len(req.Messages)-1].Text, "../label") {
			return core.Reply{}, core.ErrInvalid
		}
		return core.Reply{Text: "ok"}, nil
	})
	a, err := core.NewAgent(core.AgentConfig{Model: m, Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := a.Run(t.Context(), "echo"); err != nil || result.Text != "ok" || step != 2 {
		t.Fatal(result, step, err)
	}
}
