package workbench

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

// Build the SDK input independently of the desktop adapter. Match the whole
// selection, including model pins, role limits, and omitted vs empty sets.
func TestPolicyAppAndHostParity(t *testing.T) {
	h := policyHost(t)
	h.mode = core.FullAccess
	savePolicy(t, h, func(d *settings.Document) {
		m := &d.Catalog.Providers[0].Models[0]
		m.Reasoning, m.ReasoningLevels = true, []string{"low", "high"}
		d.Preferences.Permission, d.Preferences.Mode = settings.PermissionFull, settings.ModeProject
		d.Preferences.ReasoningEffort = "high"
		d.Preferences.Roles = []settings.Agent{{ID: "qa", Name: "qa", Limit: settings.PermissionReadOnly}}
	})
	snap := h.store().Snapshot()
	p := snap.Document.Catalog.Providers[0]
	frozen := catalog.SessionSettings{
		Version: snap.Version, DefaultModel: "primary", Permission: core.FullAccess,
		ReferenceMode: catalog.ReferenceProject, ReasoningEffort: "high",
		Roles: []catalog.SessionRole{{ID: "qa", Name: "qa", Limit: core.ReadOnly}},
		Models: []catalog.ModelRoute{
			{ID: "primary", Provider: p.ID, Protocol: p.Protocol, Endpoint: p.URL, Request: "remote-a", Tools: true, Levels: []string{"low", "high"}},
			{ID: "audit", Provider: p.ID, Protocol: p.Protocol, Endpoint: p.URL, Request: "remote-b"},
		},
	}
	w := catalog.Workspace{ID: "w", ProjectID: "p"}
	direct := catalog.SessionPolicy{Workspace: w, Ceiling: core.FullAccess, Snapshot: func() catalog.SessionSettings { return frozen }}
	hosted := h.policy()
	hosted.Workspace = w
	pin := catalog.RouteID("primary", p.ID, p.Protocol, p.URL, "remote-a", true)
	current := &app.SessionInfo{Scope: "w", AccessMode: core.ReadOnly, ReferenceMode: catalog.ReferenceProject, ModelID: pin, ReasoningEffort: "high"}
	for _, tc := range []struct {
		name string
		in   app.SessionIntent
		mode core.AccessMode
		err  error
	}{
		{"manual", app.SessionIntent{Scope: "w"}, core.FullAccess, nil},
		{"bot", app.SessionIntent{Scope: "p", BotWorkspaceID: "w"}, core.WorkspaceWrite, nil},
		{"remote", app.SessionIntent{Scope: "w", Remote: true}, core.WorkspaceWrite, nil},
		{"idle", app.SessionIntent{Scope: "w", Current: current, Change: app.SessionChange{ModelID: "audit"}}, core.ReadOnly, nil},
		{"live", app.SessionIntent{Scope: "w", Current: current, Change: app.SessionChange{RunID: "r", ModelID: "primary", ReasoningEffort: new("low")}}, core.ReadOnly, nil},
		{"follow chat", app.SessionIntent{Scope: "w", Current: current, Change: app.SessionChange{Mode: core.AutoApprove, Confirmed: true}}, core.AutoApprove, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.Ceiling = core.FullAccess
			a, errA := direct.EngineConfig().SessionPolicy.SelectSession(t.Context(), tc.in)
			b, errB := hosted.EngineConfig().SessionPolicy.SelectSession(t.Context(), tc.in)
			if !errors.Is(errA, tc.err) || !errors.Is(errB, tc.err) || !reflect.DeepEqual(a.Config, b.Config) || a.Tools != b.Tools || a.Config.Mode != tc.mode {
				t.Fatalf("version %d: direct %+v (%v), host %+v (%v)", snap.Version, a.Config, errA, b.Config, errB)
			}
			if tc.err != nil {
				return
			}
			c := a.Config
			switch tc.name {
			case "idle":
				if a.Tools || c.ModelID != catalog.RouteID("audit", p.ID, p.Protocol, p.URL, "remote-b", false) || c.ReasoningEffort != "" || !c.Toolset.IsSet() || len(c.Toolset.Names())+len(c.Delegates) != 0 {
					t.Fatal("text-only model inherited tools or effort", c)
				}
			case "live":
				if !a.Tools || c.ModelID != pin || c.ReasoningEffort != "low" || len(c.Toolset.Names())+len(c.Delegates) != 0 {
					t.Fatal("live switch changed the frozen tool or role selection", c)
				}
			default:
				mainTools := toolset.Coding().With(toolset.Jobs, toolset.ResultRead, toolset.Discovery, toolset.FileOps, toolset.Delegation, toolset.ChildReport)
				if tc.name != "bot" {
					mainTools = mainTools.With(toolset.Todo, toolset.Questions)
				}
				main := mainTools.Names()
				child := toolset.ReadOnly().With(toolset.ResultRead, toolset.Discovery, toolset.ChildReport).Names()
				if !a.Tools || c.ModelID != pin || c.ReasoningEffort != "high" || !slices.Equal(c.Toolset.Names(), main) || len(c.Delegates) != 1 ||
					c.Delegates[0].Mode != core.ReadOnly || c.Delegates[0].Name != "qa" || !slices.Equal(c.Delegates[0].Toolset.Names(), child) {
					t.Fatal("incorrect grants", c)
				}
			}
		})
	}
}

// A settings save during the last (main model) credential lookup used to
// escape the host's earlier version check. No write or dispatch may survive.
func TestPolicyConcurrentSaveDuringResolution(t *testing.T) {
	for _, operation := range []string{"create", "bot", "idle", "live", "reviewer"} {
		t.Run(operation, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			h := policyHost(t)
			cfg := h.engineConfig()
			primary := h.models().selected
			started := make(chan struct{}, 1)
			var mu sync.Mutex
			var onResolve func()
			cfg.Models = app.ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
				if id == primary {
					mu.Lock()
					f := onResolve
					onResolve = nil
					mu.Unlock()
					if f != nil {
						f()
					}
				}
				return core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
					if operation == "live" {
						started <- struct{}{}
						<-ctx.Done()
						return core.Reply{}, ctx.Err()
					}
					return core.Reply{Text: "ok"}, nil
				}), nil
			})
			w, e := policyManager(t, h, cfg)
			q := request{WorkspaceID: w.ID, ModelID: "primary"}
			if operation == "idle" || operation == "live" || operation == "reviewer" {
				s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
				if err != nil {
					t.Fatal(err)
				}
				if operation == "live" {
					r, err := s.Send(ctx, "wait")
					if err != nil {
						t.Fatal(err)
					}
					q.RunID = r.ID
					select {
					case <-started:
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
				q.SessionID, q.Version = s.ID, s.Version
			}
			mu.Lock()
			onResolve = func() {
				saved := make(chan error, 1)
				go func() {
					store := h.store()
					snap := store.Snapshot()
					snap.Document.Preferences.Permission = settings.PermissionReadOnly
					_, err := store.Save(snap.Version, snap.Document, nil)
					saved <- err
				}()
				select {
				case err := <-saved:
					if err != nil {
						t.Error(err)
					}
				case <-ctx.Done():
					t.Error("model resolution blocked the settings writer")
				}
			}
			mu.Unlock()
			var err error
			switch operation {
			case "create":
				_, err = e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
			case "reviewer":
				s, getErr := e.Sessions().Get(ctx, q.SessionID)
				if getErr != nil {
					t.Fatal(getErr)
				}
				_, err = s.SetApprovalModel(ctx, primary, app.Expect(q.Version))
			case "bot":
				_, err = e.StartBotSession(ctx, app.BotSession{ItemID: "one", SourceKey: "send", WorkspaceID: w.ID, Scope: w.ProjectID, Text: "inspect", Mode: core.WorkspaceWrite})
			default:
				_, err = h.sessionOptions(ctx, e, q)
			}
			if !errors.Is(err, settings.ErrConflict) {
				t.Fatalf("save while resolving %s must conflict, got %v", operation, err)
			}
			list, err := e.Sessions().List(ctx, "", app.Page{})
			if err != nil || q.SessionID == "" && len(list.Items) != 0 || q.SessionID != "" && (len(list.Items) != 1 || list.Items[0].Version != q.Version) {
				t.Fatalf("rejected %s changed sessions: %+v, %v", operation, list, err)
			}
		})
	}
}

func TestPolicyRechecksApprovalWithoutPermissionChange(t *testing.T) {
	ctx := t.Context()
	h := policyHost(t)
	h.mode = core.FullAccess
	savePolicy(t, h, func(d *settings.Document) {
		d.Catalog.ApprovalModel = "audit"
		d.Preferences.Permission = settings.PermissionAuto
	})
	w, e := policyManager(t, h, h.engineConfig())
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[0].Models[1].Enabled = false })
	q := request{WorkspaceID: w.ID, SessionID: s.ID, Version: s.Version, Mode: settings.ModeHistory}
	if _, err = h.sessionOptions(ctx, e, q); !errors.Is(err, errApprovalModel) {
		t.Fatalf("changed an auto-approved session without a reviewer: %v", err)
	}
	if got, err := e.Sessions().Get(ctx, s.ID); err != nil || got.Version != s.Version || got.ReferenceMode != s.ReferenceMode {
		t.Fatal("rejected change mutated the session", got, err)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.ApprovalModel = "" })
	if _, err = h.sessionOptions(ctx, e, q); err != nil {
		t.Fatal("restoring follow mode should allow the edit", err)
	}
}

func TestPolicyRejectsExplicitToolOverride(t *testing.T) {
	h := policyHost(t)
	savePolicy(t, h, func(d *settings.Document) { d.Preferences.Mode = settings.ModeFresh })
	w, e := policyManager(t, h, h.engineConfig())
	if _, err := e.Sessions().Create(t.Context(), app.SessionConfig{Scope: w.ID, Toolset: toolset.Coding()}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("explicit tool set escaped fresh mode: %v", err)
	}
}
