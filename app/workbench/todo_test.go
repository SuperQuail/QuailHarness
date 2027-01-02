package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestTodoRemoteBoundToWorkspace(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	root := t.TempDir()
	localRunner, err := local.New(local.Config{Root: root, StateDir: t.TempDir()})
	check(t, err)
	remote := &plainRemote{Runner: localRunner, backing: root, resolved: "/srv/plain", id: "fake"}
	started := make(chan core.Request, 1)
	snap := policySettings(nil)
	snap.Resolve = func(context.Context, string, CredentialLookup) (core.LanguageModel, error) {
		return policyModel{func(ctx context.Context, req core.Request) (core.Reply, error) {
			started <- req
			<-ctx.Done()
			return core.Reply{}, ctx.Err()
		}}, nil
	}
	p := SessionPolicy{Ceiling: core.FullAccess, Snapshot: func() SessionSettings { return snap }}
	m := manager(t, Config{DataDir: t.TempDir(), Engine: p.EngineConfig(), Remote: func(context.Context, Workspace) (Remote, error) { return remote, nil }})
	w := register(t, m, OpenInput{Host: "fake", Root: remote.Root()})
	e := engine(t, m, w)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID, Mode: core.FullAccess})
	check(t, err)
	r, err := s.Send(ctx, "plan")
	check(t, err)
	select {
	case req := <-started:
		if s.AccessMode != core.WorkspaceWrite || !offers(req, "todo_write") || !offers(req, "todo_list") {
			t.Fatal("remote scope or ceiling")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	def, _ := app.BuiltinTool("todo_write")
	call := core.ToolCall{Tool: def.Ref, Args: json.RawMessage(`{"expected_version":0,"items":[{"id":"check","text":"check","status":"pending"}]}`)}
	v, err := e.Tools().Call(ctx, r.TaskID, call, app.Key("first"))
	check(t, err)
	if v.State != "Succeeded" {
		t.Fatal(v)
	}
	remote.resolved = "/srv/rebound"
	call.Args = json.RawMessage(`{"expected_version":1,"items":[]}`)
	if v, err := e.Tools().Call(ctx, r.TaskID, call, app.Key("wrong-root")); err == nil && v.State != "Denied" {
		t.Fatal("changed root", v)
	}
	remote.resolved = remote.Root()
	snap.Models[0].Request = "another-model"
	snap.Version++
	if _, err := e.Tools().Call(ctx, r.TaskID, call, app.Key("wrong-model")); !errors.Is(err, ErrModelRoute) {
		t.Fatal("changed route", err)
	}
	if got, err := s.RunSnapshot(ctx); err != nil || got.TodoPlan == nil || got.TodoPlan.Version != 1 {
		t.Fatal(got, err)
	}
}

func TestTodoIdleEditPreservesGrants(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	requests := make(chan core.Request, 1)
	snap := policySettings(requests)
	snap.Permission = core.ReadOnly
	p := SessionPolicy{Ceiling: core.ReadOnly, Workspace: Workspace{ID: "w", ProjectID: "p"}, Snapshot: func() SessionSettings { return snap }}
	cfg := p.EngineConfig()
	cfg.Root, cfg.DataDir = t.TempDir(), t.TempDir()
	// Reproduce the pre-checklist engine selection without seeding storage.
	prior := cfg
	prior.Toolset = ProjectTools(core.ReadOnly).With(toolset.Delegation)
	old, err := app.Open(ctx, prior)
	check(t, err)
	s, err := old.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
	check(t, err)
	check(t, old.Close())
	e, err := app.Open(ctx, cfg)
	check(t, err)
	defer func() { check(t, e.Close()) }()
	verify := func(id string, want bool) {
		t.Helper()
		current, err := e.Sessions().Get(ctx, id)
		check(t, err)
		r, err := current.Send(ctx, "verify current grants")
		check(t, err)
		_, err = e.Runs().Wait(ctx, r.ID)
		check(t, err)
		select {
		case req := <-requests:
			if !offers(req, "read_file") || offers(req, "write_file") || offers(req, "todo_list") != want || offers(req, "todo_write") != want {
				t.Fatalf("wanted TODO=%v, got list=%v write=%v read_file=%v write_file=%v", want, offers(req, "todo_list"), offers(req, "todo_write"), offers(req, "read_file"), offers(req, "write_file"))
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	verify(s.ID, false)
	fresh, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
	check(t, err)
	narrow, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w", MainToolset: prior.Toolset})
	check(t, err)
	change := func(id string, q app.SessionChange) {
		t.Helper()
		current, err := e.Sessions().Get(ctx, id)
		check(t, err)
		q.WorkspaceID, q.SessionID, q.Version = "w", current.ID, current.Version
		_, err = e.ChangeSession(ctx, q)
		check(t, err)
	}
	for _, session := range []*app.Session{s, narrow, fresh} {
		level := ""
		change(session.ID, app.SessionChange{ReasoningEffort: &level})
		verify(session.ID, session == fresh)
		change(session.ID, app.SessionChange{ModelID: "next"})
		verify(session.ID, session == fresh)
	}
	// An explicit switch from a tool-free configuration is a new selection.
	change(fresh.ID, app.SessionChange{ReferenceMode: ReferenceFresh})
	change(fresh.ID, app.SessionChange{ReferenceMode: ReferenceProject})
	verify(fresh.ID, true)
	change(fresh.ID, app.SessionChange{ModelID: "plain"})
	change(fresh.ID, app.SessionChange{ModelID: "main"})
	verify(fresh.ID, true)
}

func TestTodoWorkspaceSelection(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode core.AccessMode
		want bool
	}{{"read-only", core.ReadOnly, true}, {"write", core.WorkspaceWrite, true}, {"history", core.WorkspaceWrite, true}, {"limited", core.ReadOnly, true}, {"text", core.WorkspaceWrite, false}, {"fresh", core.WorkspaceWrite, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			requests := make(chan core.Request, 3)
			snap := policySettings(requests)
			snap.Permission = tc.mode
			switch tc.name {
			case "text":
				snap.DefaultModel = "plain"
			case "fresh":
				snap.ReferenceMode = ReferenceFresh
			case "history":
				snap.ReferenceMode = ReferenceHistory
			case "limited":
				snap.Permission = core.FullAccess
				snap.Roles = append(snap.Roles, SessionRole{ID: "main", Limit: core.ReadOnly})
			}
			// Hold the run open. A rejected SDK call against a finished run
			// would not establish whether the model's grant was enforced.
			finish := make(chan struct{})
			resolve := snap.Resolve
			snap.Resolve = func(ctx context.Context, id string, lookup CredentialLookup) (core.LanguageModel, error) {
				model, err := resolve(ctx, id, lookup)
				if err != nil {
					return nil, err
				}
				return policyModel{func(ctx context.Context, req core.Request) (core.Reply, error) {
					reply, err := model.Generate(ctx, req)
					select {
					case <-finish:
						return reply, err
					case <-ctx.Done():
						return core.Reply{}, ctx.Err()
					}
				}}, nil
			}
			p := SessionPolicy{Ceiling: core.WorkspaceWrite, Workspace: Workspace{ID: "w", ProjectID: "p"}, Snapshot: func() SessionSettings { return snap }}
			e := policyEngine(t, p)
			s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "w"})
			check(t, err)
			run, err := s.Send(ctx, "direct")
			check(t, err)
			if s.AccessMode != tc.mode {
				t.Fatal("mode widened", s.AccessMode)
			}
			var req core.Request
			select {
			case req = <-requests:
			case <-time.After(10 * time.Second):
				t.Fatal("no model request")
			}
			def, _ := app.BuiltinTool("todo_write")
			call := core.ToolCall{Tool: def.Ref, Args: json.RawMessage(`{"expected_version":0,"items":[]}`)}
			v, err := e.Tools().Call(ctx, run.TaskID, call)
			if tc.want && (err != nil || v.State != "Succeeded") || !tc.want && !errors.Is(err, core.ErrDenied) && (err != nil || v.State != "Denied") {
				t.Fatal("direct SDK write", v, err)
			}
			if got, err := s.RunSnapshot(ctx); err != nil || (got.TodoPlan != nil) != tc.want {
				t.Fatal("plan grant", got, err)
			}
			close(finish)
			_, err = e.Runs().Wait(ctx, run.ID)
			check(t, err)
			if offers(req, "todo_write") != tc.want || offers(req, "todo_list") != tc.want || offers(req, "task_create") || tc.mode == core.ReadOnly && offers(req, "write_file") {
				t.Errorf("manual workspace wanted TODO=%t, got write=%t list=%t", tc.want, offers(req, "todo_write"), offers(req, "todo_list"))
			}
			r, err := e.StartBotSession(ctx, app.BotSession{ItemID: "dispatch", SourceKey: "send", WorkspaceID: "w", Scope: "p", Text: "bot", Mode: core.ReadOnly})
			check(t, err)
			_, err = e.Runs().Wait(ctx, r.ID)
			check(t, err)
			if bot := <-requests; offers(bot, "todo_write") || offers(bot, "todo_list") {
				t.Fatal("Bot got workspace checklist tools")
			}
		})
	}
}
