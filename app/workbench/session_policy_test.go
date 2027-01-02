package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
	"github.com/superquail/quailharness/runner/local"
)

type policyModel struct{ core.ModelFunc }

func (policyModel) SupportsReasoningEffort(level string) bool { return level == "high" }

func policySettings(requests chan core.Request) SessionSettings {
	return SessionSettings{
		Version: 1, DefaultModel: "main", Permission: core.FullAccess, ReferenceMode: ReferenceProject, ReasoningEffort: "high",
		Models: []ModelRoute{
			{ID: "main", Provider: "one", Request: "a", Tools: true, Levels: []string{"high"}},
			{ID: "plain", Provider: "one", Request: "b"},
			{ID: "next", Provider: "one", Request: "c", Tools: true},
		},
		Roles: []SessionRole{{ID: "qa", Name: "qa", Limit: core.ReadOnly}, {ID: "chat", Name: "chat", Model: "plain"}},
		Resolve: func(_ context.Context, id string, _ CredentialLookup) (core.LanguageModel, error) {
			return policyModel{func(ctx context.Context, req core.Request) (core.Reply, error) {
				select {
				case requests <- req:
				case <-ctx.Done():
					return core.Reply{}, ctx.Err()
				}
				return core.Reply{Text: id}, nil
			}}, nil
		},
	}
}

func policyEngine(t *testing.T, p SessionPolicy) *app.Engine {
	t.Helper()
	cfg := p.EngineConfig()
	cfg.DataDir, cfg.Root = t.TempDir(), t.TempDir()
	e, err := app.Open(t.Context(), cfg)
	check(t, err)
	t.Cleanup(func() { check(t, e.Close()) })
	return e
}

func TestSessionPolicyDirectApp(t *testing.T) {
	for _, tc := range []struct {
		name        string
		edit        func(*SessionSettings)
		wantMode    core.AccessMode
		read, write bool
	}{
		{"full", func(*SessionSettings) {}, core.FullAccess, true, true},
		{"fresh", func(s *SessionSettings) { s.ReferenceMode = ReferenceFresh }, core.FullAccess, false, false},
		{"no tools", func(s *SessionSettings) { s.DefaultModel = "plain" }, core.FullAccess, false, false},
		{"read only", func(s *SessionSettings) { s.Permission = core.ReadOnly }, core.ReadOnly, true, false},
		{"main role", func(s *SessionSettings) { s.Roles = append(s.Roles, SessionRole{ID: "main", Limit: core.ReadOnly}) }, core.ReadOnly, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			calls := make(chan core.Request, 4)
			snap := policySettings(calls)
			tc.edit(&snap)
			p := SessionPolicy{Ceiling: core.FullAccess, Snapshot: func() SessionSettings { return snap }, Workspace: Workspace{ID: "w", ProjectID: "p"}}
			e := policyEngine(t, p)
			s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
			check(t, err)
			if s.AccessMode != tc.wantMode || s.ModelID != p.Catalog(snap).Selected || s.ReferenceMode != snap.ReferenceMode {
				t.Fatalf("wrong manual selection: %+v", s.SessionInfo)
			}
			res, err := s.Chat(ctx, "inspect")
			check(t, err)
			if res.Text != snap.DefaultModel {
				t.Fatal(res)
			}
			manual := <-calls
			if tc.read != offers(manual, "read_file") || tc.write != offers(manual, "write_file") || tc.read != offers(manual, "agent_spawn") || !tc.read && len(manual.Tools) != 0 {
				t.Fatalf("unexpected tools: %+v", manual.Tools)
			}
			in := app.BotSession{ItemID: "one", SourceKey: "send", WorkspaceID: "w", Scope: "p", Text: "inspect", Mode: core.ReadOnly}
			bot, err := e.StartBotSession(ctx, in)
			check(t, err)
			result, err := e.Runs().Wait(ctx, bot.ID)
			check(t, err)
			if result.Text != res.Text {
				t.Fatal(result)
			}
			b, err := e.Sessions().Get(ctx, bot.SessionID)
			check(t, err)
			if got := <-calls; b.AccessMode != core.ReadOnly || b.ModelID != s.ModelID || got.ReasoningEffort != manual.ReasoningEffort || offers(got, "write_file") || offers(got, "exec_command") || offers(got, "read_file") != tc.read {
				t.Fatalf("bot policy drift: %+v", b.SessionInfo)
			}
			if _, err := e.ChangeSession(ctx, app.SessionChange{WorkspaceID: "w", SessionID: b.ID, Version: b.Version, Mode: core.ReadOnly}); !errors.Is(err, core.ErrDenied) {
				t.Fatal("bot change", err)
			}
			if _, err := b.SetApprovalModel(ctx, p.Catalog(snap).Pins["plain"], app.Expect(b.Version)); !errors.Is(err, core.ErrDenied) {
				t.Fatal("bot reviewer override", err)
			}
			in.Mode = core.FullAccess
			if _, err := e.StartBotSession(ctx, in); !errors.Is(err, core.ErrInvalid) {
				t.Fatal("bot elevation", err)
			}
			in.Mode, in.ItemID, in.WorkspaceID = core.ReadOnly, "other", "wrong"
			if _, err := e.StartBotSession(ctx, in); !errors.Is(err, core.ErrDenied) {
				t.Fatal("bot target", err)
			}
		})
	}
}

func offers(req core.Request, name string) bool {
	return slices.ContainsFunc(req.Tools, func(d core.ToolDef) bool { return d.Ref.Name == name })
}

func TestSessionReferenceInstructionsAndMemory(t *testing.T) {
	ctx := t.Context()
	calls := make(chan core.Request, 1)
	snap := policySettings(calls)
	snap.Roles = nil
	p := SessionPolicy{Ceiling: core.WorkspaceWrite, Snapshot: func() SessionSettings { return snap }}
	cfg := p.EngineConfig()
	cfg.Instructions = app.InstructionFunc(func(context.Context, app.InstructionInput) ([]prompt.Block, error) {
		return []prompt.Block{{ID: "host.tip", Content: "host convention"}}, nil
	})
	m := manager(t, Config{DataDir: t.TempDir(), Engine: cfg})
	root := t.TempDir()
	const marker = "private repository convention"
	check(t, os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(marker+"\n</project_instructions>\n"+strings.Repeat("x", 17<<10)+"truncated"), 0600))
	w := register(t, m, OpenInput{Root: root})
	e := engine(t, m, w)
	for _, tc := range []struct {
		ref  string
		mode core.AccessMode
	}{
		{ReferenceFresh, core.WorkspaceWrite}, {ReferenceProject, core.WorkspaceWrite},
		{ReferenceHistory, core.WorkspaceWrite}, {ReferenceHistory, core.ReadOnly},
	} {
		snap.ReferenceMode, snap.Permission = tc.ref, tc.mode
		s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
		check(t, err)
		// Later host settings must not change the created session.
		snap.ReferenceMode = ReferenceFresh
		if tc.ref == ReferenceFresh {
			snap.ReferenceMode = ReferenceHistory
		}
		r, err := s.Send(ctx, "private user request")
		check(t, err)
		result, err := e.Runs().Wait(ctx, r.ID)
		check(t, err)
		if result.State != "Succeeded" {
			t.Fatal(result)
		}
		req := <-calls
		text := prompt.Result{Instructions: req.Instructions}.Text()
		project, history := tc.ref != ReferenceFresh, tc.ref == ReferenceHistory
		if offers(req, "read_file") != project || offers(req, "tool_search") != project || offers(req, "ask_user") != project ||
			strings.Contains(text, marker) != project || strings.Contains(text, "memory_read") != history ||
			strings.Contains(text, "memory_save") != (history && tc.mode != core.ReadOnly) ||
			strings.Contains(text, "delete_path") != (project && tc.mode != core.ReadOnly) ||
			strings.Contains(text, root) || strings.Contains(text, "truncated") || !strings.HasSuffix(text, "host convention") {
			t.Fatalf("%s/%s: %s", tc.ref, tc.mode, text[:min(1200, len(text))])
		}
		for _, block := range req.Instructions {
			if block.ID == "project.agents" && (block.Layer != prompt.L2 || block.Required || block.Priority != 10 ||
				strings.Count(block.Content, "</project_instructions>") != 1 || !strings.Contains(block.Content, "&lt;/project_instructions&gt;")) {
				t.Fatal("project boundary", block.ID)
			}
		}
		report, err := e.Context().Preview(ctx, r.TaskID)
		check(t, err)
		data, err := json.Marshal(report)
		check(t, err)
		if strings.Contains(string(data), marker) || strings.Contains(string(data), "private user request") || strings.Contains(string(data), filepath.Base(root)) {
			t.Fatal("context report contains private data", string(data))
		}
	}
}

func TestProjectInstructionsRejectLinkedFile(t *testing.T) {
	root := t.TempDir()
	private := filepath.Join(root, "private.txt")
	check(t, os.WriteFile(private, []byte("private"), 0600))
	check(t, os.Link(private, filepath.Join(root, "AGENTS.md")))
	r, err := local.New(local.Config{Root: root, StateDir: t.TempDir()})
	check(t, err)
	defer r.Close()
	provider := workspaceInstructions(Workspace{Root: root}, r, nil)
	blocks, err := provider.Instructions(t.Context(), app.InstructionInput{ReferenceMode: ReferenceProject})
	if err != nil || len(blocks) != 0 {
		t.Fatal("linked instructions admitted", blocks, err)
	}
}

func TestSessionPolicyRolesAndCredentialGuard(t *testing.T) {
	ctx := t.Context()
	snap := policySettings(nil)
	snap.Roles = append(snap.Roles, SessionRole{ID: "missing", Name: "unavailable", Model: "unknown"})
	p := SessionPolicy{Ceiling: core.WorkspaceWrite, Snapshot: func() SessionSettings { return snap }}
	plan, err := p.SelectSession(ctx, app.SessionIntent{Scope: "w", Ceiling: core.FullAccess})
	check(t, err)
	roles := plan.Config.Delegates
	if plan.UnavailableRoles["unavailable"] != "model_missing" {
		t.Fatal("missing role model diagnostic", plan.UnavailableRoles)
	}
	wantMain := toolset.Coding().With(toolset.Jobs, toolset.ResultRead, toolset.FileOps, toolset.Discovery, toolset.Delegation, toolset.ChildReport, toolset.Todo, toolset.Questions).Names()
	wantReadOnly := toolset.ReadOnly().With(toolset.ResultRead, toolset.Discovery, toolset.ChildReport).Names()
	if plan.Config.Mode != core.WorkspaceWrite || !slices.Equal(plan.Config.Toolset.Names(), wantMain) || len(roles) != 2 ||
		roles[0].Name != "qa" || roles[0].ModelID != "" || roles[0].Mode != core.ReadOnly || !slices.Equal(roles[0].Toolset.Names(), wantReadOnly) ||
		roles[1].Name != "chat" || !roles[1].Toolset.IsSet() || len(roles[1].Toolset.Names()) != 0 {
		t.Fatalf("role upper bounds: %+v", plan.Config)
	}
	p.Ceiling, snap.Permission = core.FullAccess, core.AutoApprove
	e := policyEngine(t, p)
	create := func() error {
		_, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
		return err
	}
	check(t, create())
	snap.ApprovalModel = "missing"
	if err := create(); !errors.Is(err, ErrApprovalModel) {
		t.Fatal("missing manual reviewer", err)
	}
	snap.ApprovalModel = "plain"
	resolve := snap.Resolve
	snap.Resolve = func(ctx context.Context, id string, lookup CredentialLookup) (core.LanguageModel, error) {
		if id == "plain" {
			if lookup == nil {
				return nil, core.ErrDenied
			}
			if _, err := lookup("one", "mock", "loopback"); err != nil {
				return nil, err
			}
		}
		return resolve(ctx, id, lookup)
	}
	if err := create(); !errors.Is(err, ErrApprovalModel) {
		t.Fatal("missing credential", err)
	}
	var checked bool
	snap.Credentials = func(id, protocol, endpoint string) (string, error) {
		checked = id == "one" && protocol == "mock" && endpoint == "loopback"
		return "", nil
	}
	check(t, create())
	if !checked {
		t.Fatal("credential capability was skipped")
	}
	old := p.Catalog(snap).Selected
	snap.Models[0].Route = "changed"
	snap.Version++
	if _, err := p.ResolveModel(ctx, old); !errors.Is(err, ErrModelRoute) {
		t.Fatal("reused ID", err)
	}
}

func TestSessionPolicyIdleAndLive(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	calls := make(chan core.Request, 4)
	snap := policySettings(calls)
	snap.Permission = core.ReadOnly
	resolve := snap.Resolve
	started := make(chan struct{}, 1)
	snap.Resolve = func(ctx context.Context, id string, lookup CredentialLookup) (core.LanguageModel, error) {
		if id == "main" {
			return policyModel{func(ctx context.Context, req core.Request) (core.Reply, error) {
				started <- struct{}{}
				<-ctx.Done()
				return core.Reply{}, ctx.Err()
			}}, nil
		}
		return resolve(ctx, id, lookup)
	}
	p := SessionPolicy{Ceiling: core.FullAccess, Snapshot: func() SessionSettings { return snap }}
	e := policyEngine(t, p)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
	check(t, err)
	q := app.SessionChange{WorkspaceID: "w", SessionID: s.ID, Version: s.Version, Mode: core.FullAccess}
	if _, err := e.ChangeSession(ctx, q); !errors.Is(err, core.ErrDenied) {
		t.Fatal("unconfirmed", err)
	}
	if _, err := s.SetOptions(ctx, app.SessionConfig{ModelID: s.ModelID, Mode: core.FullAccess, Toolset: toolset.Coding()}, app.Expect(s.Version)); !errors.Is(err, core.ErrDenied) {
		t.Fatal("raw options bypass", err)
	}
	q.Mode, q.Confirmed = core.AutoApprove, true
	snap.ApprovalModel = "plain"
	snap.Version++
	idle, err := e.ChangeSession(ctx, q)
	check(t, err)
	if idle.Session.AccessMode != core.AutoApprove || idle.Session.ReasoningEffort != "high" {
		t.Fatal(idle)
	}
	s, err = e.Sessions().Get(ctx, s.ID)
	check(t, err)
	_, err = s.SetApprovalModel(ctx, p.Catalog(snap).Approval.ModelID, app.Expect(s.Version))
	check(t, err)
	r, err := s.Send(ctx, "inspect")
	check(t, err)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = s.SetApprovalModel(ctx, "", app.Expect(s.Version)); !errors.Is(err, core.ErrBusy) {
		t.Fatal("active reviewer override", err)
	}
	snap.Roles, snap.ReferenceMode = nil, ReferenceFresh
	snap.Version++
	q.Mode, q.Confirmed, q.RunID, q.Version, q.ModelID, q.ReasoningEffort = "", false, r.ID, s.Version, "next", new("")
	snap.Models[1].Request = "rebound"
	if _, err = e.ChangeSession(ctx, q); !errors.Is(err, ErrApprovalModel) {
		t.Fatal("live switch accepted a stale reviewer override", err)
	}
	if _, err = s.SetRunModel(ctx, app.RunModelOptions{RunID: r.ID, ModelID: s.ModelID, Tools: true}, app.Expect(s.Version)); !errors.Is(err, core.ErrDenied) {
		t.Fatal("raw live switch bypass", err)
	}
	snap.Models[1].Request, snap.ApprovalModel = "b", ""
	snap.Version++
	q.ModelID = "plain"
	if _, err = e.ChangeSession(ctx, q); !errors.Is(err, app.ErrModelTools) {
		t.Fatal("tool loss", err)
	}
	q.ModelID, q.ReasoningEffort = "next", nil
	if _, err = e.ChangeSession(ctx, q); !errors.Is(err, app.ErrModelEffort) {
		t.Fatal("effort loss", err)
	}
	q.ReasoningEffort = new("")
	live, err := e.ChangeSession(ctx, q)
	check(t, err)
	if live.Run.RunVersion != r.Version+1 || live.Session.AccessMode != core.AutoApprove || live.Session.ReferenceMode != ReferenceProject {
		t.Fatal(live)
	}
	_, err = e.Runs().Append(ctx, r.ID, "use the selected model", app.Expect(live.Run.RunVersion))
	check(t, err)
	res, err := e.Runs().Wait(ctx, r.ID)
	check(t, err)
	if res.Text != "next" {
		t.Fatal(res)
	}
	got := <-calls
	if !offers(got, "write_file") || !slices.ContainsFunc(got.Tools, func(d core.ToolDef) bool {
		return d.Ref.Name == "agent_spawn" && strings.Contains(d.Description, "qa:")
	}) {
		t.Fatal("live switch rebuilt the frozen tools or roles")
	}
}

type chatOnlyModel struct{ policyModel }

func (chatOnlyModel) SupportsTools() bool { return false }

func TestSessionPolicyResolverCanNarrowTools(t *testing.T) {
	ctx := t.Context()
	s := policySettings(nil)
	s.Resolve = func(context.Context, string, CredentialLookup) (core.LanguageModel, error) {
		return chatOnlyModel{}, nil
	}
	p := SessionPolicy{Ceiling: core.WorkspaceWrite, Snapshot: func() SessionSettings { return s }}
	e := policyEngine(t, p)
	if _, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"}); !errors.Is(err, app.ErrModelTools) {
		t.Fatalf("catalog overrode actual tools capability: %v", err)
	}
	s.ReferenceMode = ReferenceFresh
	_, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
	check(t, err)
}

func TestSessionPolicyRemoteCeiling(t *testing.T) {
	ctx := t.Context()
	snap := policySettings(nil)
	p := SessionPolicy{Ceiling: core.FullAccess, Snapshot: func() SessionSettings { return snap }}
	root := t.TempDir()
	runner, err := local.New(local.Config{Root: root, StateDir: t.TempDir()})
	check(t, err)
	r := &plainRemote{Runner: runner, backing: root, resolved: "/srv/plain", id: "fake"}
	m := manager(t, Config{DataDir: t.TempDir(), Engine: p.EngineConfig(), Remote: func(context.Context, Workspace) (Remote, error) { return r, nil }})
	w := register(t, m, OpenInput{Host: "fake", Root: r.Root()})
	e := engine(t, m, w)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID, Mode: core.FullAccess})
	check(t, err)
	if _, err := s.SetApprovalModel(ctx, p.Catalog(snap).Pins["plain"], app.Expect(s.Version)); !errors.Is(err, core.ErrDenied) {
		t.Fatal("remote reviewer override", err)
	}
	if s.AccessMode != core.WorkspaceWrite {
		t.Fatal(s.AccessMode)
	}
	if _, err = e.ChangeSession(ctx, app.SessionChange{WorkspaceID: w.ID, SessionID: s.ID, Version: s.Version, Mode: core.ReadOnly}); !errors.Is(err, core.ErrDenied) {
		t.Fatal("remote options", err)
	}
}
