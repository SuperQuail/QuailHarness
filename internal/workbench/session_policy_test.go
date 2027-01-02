package workbench

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func policyHost(t *testing.T) *host {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &host{settings: store, mode: core.WorkspaceWrite}
	savePolicy(t, h, func(d *settings.Document) {
		d.Catalog = settings.Catalog{DefaultModel: "primary", Providers: []settings.Provider{{
			ID: "local", Name: "Local", Enabled: true, Protocol: settings.ProtocolCompatible, URL: "http://127.0.0.1:1/v1",
			Models: []settings.Model{
				{ID: "primary", Request: "remote-a", Name: "A", Kind: settings.KindChat, Enabled: true, Tools: true},
				{ID: "audit", Request: "remote-b", Name: "B", Kind: settings.KindChat, Enabled: true},
				{ID: "off", Request: "remote-c", Kind: settings.KindChat, Tools: true},
			},
		}}}
		d.Preferences.Roles = append(d.Preferences.Roles,
			settings.Agent{ID: "qa", Name: "质检", Job: "核对", Prompt: "保留原文", Model: "audit", Delegate: true},
			settings.Agent{ID: "disabled", Name: "禁用", Model: "off"},
			settings.Agent{ID: "main", Name: "原主角色"})
	})
	return h
}

func savePolicy(t *testing.T, h *host, change func(*settings.Document)) {
	t.Helper()
	snap := h.store().Snapshot()
	change(&snap.Document)
	if _, err := h.store().Save(snap.Version, snap.Document, nil); err != nil {
		t.Fatal(err)
	}
}

func TestJobToolsFollowWritableScope(t *testing.T) {
	for _, mode := range []core.AccessMode{core.ReadOnly, core.WorkspaceWrite, core.AutoApprove, core.FullAccess} {
		for _, name := range toolset.Of(toolset.Jobs).Names() {
			if slices.Contains(projectTools(mode).Names(), name) != (mode != core.ReadOnly) {
				t.Error("unexpected job availability", mode, name)
			}
			if _, ok := core.BuiltinTool(name); !ok || !core.DefaultTool(name) {
				t.Error("job missing or deferred", name)
			}
		}
	}
}

func TestPolicySessionRequests(t *testing.T) {
	ctx := t.Context()
	h := policyHost(t)
	pins := h.models().pins
	main, child := make(chan core.Request, 8), make(chan core.Request, 1)
	cfg := h.engineConfig()
	cfg.Root = t.TempDir()
	cfg.Models = app.ModelMap{
		pins["primary"]: core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
			main <- r
			return core.Reply{Text: "ok"}, nil
		}),
		pins["audit"]: core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
			child <- r
			return core.Reply{Text: `{"summary":"checked"}`}, nil
		}),
	}
	e, err := app.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	create := func() *app.Session {
		t.Helper()
		s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "workspace"})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	chat := func(s *app.Session, opts ...app.Option) {
		t.Helper()
		if res, err := s.Chat(ctx, "check", opts...); err != nil || res.State != "Succeeded" {
			t.Fatal(res, err)
		}
	}
	s := create()
	if _, err := s.Send(ctx, "check", app.DelegateTo("禁用", "must not dispatch")); !errors.Is(err, app.ErrModelDisabled) {
		t.Fatal("disabled role lost its admission diagnostic", err)
	}
	chat(s)
	var names []string
	for _, tool := range (<-main).Tools {
		names = append(names, tool.Ref.Name)
		if tool.Ref.Name == "agent_spawn" {
			for _, role := range []string{"default", "developer", "code-review", "research", "质检"} {
				if !strings.Contains(tool.Description, role+":") {
					t.Fatal(tool.Description)
				}
			}
			if strings.Contains(tool.Description, "禁用") || strings.Contains(tool.Description, "原主角色") {
				t.Fatal(tool.Description)
			}
		}
	}
	if !slices.Contains(names, "agent_spawn") || !slices.Contains(names, "write_file") {
		t.Fatal(names)
	}
	chat(s, app.DelegateTo("质检", "check"))
	<-main
	r := <-child
	found := false
	for _, block := range r.Instructions {
		found = found || block.ID == "core.inline" && block.Content == "<role_instructions>\n保留原文\n</role_instructions>"
	}
	if !found || len(r.Tools) != 0 || len(r.Messages) != 1 {
		t.Fatal(r)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Preferences.Mode = settings.ModeFresh })
	chat(create())
	if r := <-main; len(r.Tools) != 0 || len(r.Messages) != 1 {
		t.Fatal(r)
	}
	savePolicy(t, h, func(d *settings.Document) {
		d.Preferences.Mode = settings.ModeHistory
		d.Preferences.Memory = true
		d.Catalog.DefaultModel = "audit"
	})
	chat(create())
	if r := <-child; len(r.Tools) != 0 || len(r.Messages) != 1 {
		t.Fatal(r)
	}
	chat(s)
	if r := <-main; len(r.Tools) == 0 || s.ModelID != pins["primary"] || h.models().label(s.ModelID) != "A" || h.models().label(h.models().selected) != "B" {
		t.Fatal(s.ModelID)
	}
}

func TestPolicyLimitsAndDemo(t *testing.T) {
	h := policyHost(t)
	ctx := t.Context()
	for _, mode := range []core.AccessMode{core.WorkspaceWrite, core.ReadOnly} {
		h.mode = mode
		cfg, err := h.sessionDefaults(ctx, "workspace")
		if err != nil || len(cfg.Delegates) != 4 || cfg.Mode != mode {
			t.Fatal(cfg, err)
		}
		for i, d := range cfg.Delegates[:3] {
			want := core.ReadOnly
			if i == 0 {
				want = mode
			}
			wantTools := toolset.ReadOnly().With(toolset.ResultRead, toolset.Discovery, toolset.ChildReport)
			if want == core.WorkspaceWrite {
				wantTools = toolset.Coding().With(toolset.Jobs, toolset.ResultRead, toolset.Discovery, toolset.FileOps, toolset.ChildReport)
			}
			if d.Mode != want || d.ModelID != "" || !slices.Equal(d.Toolset.Names(), wantTools.Names()) || strings.ContainsAny(d.When+d.Prompt, "，。") {
				t.Fatal(d)
			}
		}
	}
	h.mode = core.WorkspaceWrite
	savePolicy(t, h, func(d *settings.Document) { d.Preferences.Permission = settings.PermissionReadOnly })
	cfg, err := h.sessionDefaults(ctx, "workspace")
	if err != nil || !slices.Equal(cfg.Toolset.Names(), toolset.ReadOnly().With(toolset.ResultRead, toolset.Discovery, toolset.Delegation, toolset.ChildReport, toolset.Todo, toolset.Questions).Names()) || cfg.Delegates[0].Mode != core.ReadOnly {
		t.Fatal(cfg, err)
	}
	h.demo, h.fallback, h.fallbackID = true, offline{}, "host"
	demo, err := h.sessionDefaults(ctx, "workspace")
	if err != nil || demo.ModelID != "host" || len(demo.Delegates) != 4 || demo.Delegates[3].ModelID != "" {
		t.Fatal(demo, err)
	}
	for _, id := range []string{"primary", "audit", cfg.ModelID, cfg.Delegates[3].ModelID, "unknown"} {
		m, err := h.engineConfig().Models.ResolveModel(ctx, id)
		if _, ok := m.(offline); !ok || err != nil {
			t.Fatal(id, err)
		}
	}
	if _, ok := h.botModel().(offline); !ok {
		t.Fatal("online bot")
	}
	if _, err := h.settingsDiscover(ctx, request{}); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
}

func TestPolicyBotHistory(t *testing.T) {
	var seen []int
	h := &host{fallbackID: "route-a", fallback: core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		seen = append(seen, len(r.Messages))
		return core.Reply{Text: `{"action":"chat","answer":"answer"}`}, nil
	})}
	m := h.botModel()
	r := core.Request{Messages: []core.Message{{Role: "user", Text: "legacy"}, {Role: "assistant", Text: "old"}}}
	for _, pin := range []string{"route-a", "route-a", "route-b", "route-b"} {
		h.fallbackID = pin
		r.Messages = append(r.Messages, core.Message{Role: "user", Text: pin})
		if _, err := m.Generate(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		r.Messages = append(r.Messages, core.Message{Role: "assistant", Text: "answer"})
	}
	if !slices.Equal(seen, []int{1, 3, 1, 3}) {
		t.Fatal(seen)
	}
}

func TestPolicyRejectsReboundRoute(t *testing.T) {
	for _, field := range []string{"endpoint", "provider", "request", "tools", "enabled"} {
		t.Run(field, func(t *testing.T) {
			h := policyHost(t)
			pin := h.models().selected
			resolver := hostModels{h}
			if _, err := resolver.ResolveModel(t.Context(), pin); err != nil {
				t.Fatal(err)
			}
			savePolicy(t, h, func(d *settings.Document) {
				p := &d.Catalog.Providers[0]
				switch field {
				case "endpoint":
					p.URL = "http://127.0.0.1:2/v1"
				case "provider":
					p.ID = "replacement"
				case "request":
					p.Models[0].Request = "replacement"
				case "tools":
					p.Models[0].Tools = false
				case "enabled":
					p.Models[0].Enabled = false
				}
			})
			for _, old := range []string{pin, "primary"} {
				if _, err := resolver.ResolveModel(t.Context(), old); !errors.Is(err, settings.ErrModelNotFound) {
					t.Fatal(err)
				}
			}
		})
	}
}
