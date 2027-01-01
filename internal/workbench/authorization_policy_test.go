package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func TestPolicyFourLevelsAndRoutePins(t *testing.T) {
	modes := []core.AccessMode{core.ReadOnly, core.WorkspaceWrite, core.AutoApprove, core.FullAccess}
	names := []string{settings.PermissionReadOnly, settings.PermissionReadWrite, settings.PermissionAuto, settings.PermissionFull}
	for i, ceiling := range modes {
		if permissionName(ceiling) != names[i] || limited(ceiling, "") != core.ReadOnly || limited(ceiling, "unexpected") != core.ReadOnly {
			t.Fatal(ceiling)
		}
		for j, name := range names {
			if got := limited(ceiling, name); got != modes[min(i, j)] {
				t.Fatal(ceiling, name, got)
			}
		}
	}
	h := policyHost(t)
	h.mode = core.FullAccess
	cfg, err := h.sessionDefaults(t.Context(), "local")
	if err != nil || cfg.Mode != core.WorkspaceWrite || h.sessionMode() != core.WorkspaceWrite {
		t.Fatal(cfg, err)
	}
	c := h.store().Snapshot().Document.Catalog
	p := &c.Providers[0]
	m := &p.Models[0]
	pin := routeID(m.ID, p.ID, p.Protocol, p.URL, m.Request, m.Tools)
	if pin != h.catalog(c).selected {
		t.Fatal("empty preset and route changed the original pin")
	}
	p.Preset = "magpie"
	preset := h.catalog(c).selected
	m.Route = "openai-responses"
	routed := h.catalog(c)
	if pin == preset || preset == routed.selected || routed.frontendID(pin) != "" || routed.frontendID(routed.selected) != m.ID {
		t.Fatal("route or preset did not invalidate the previous pin")
	}
	unknown := routed.sessionFields(app.SessionInfo{ModelID: pin})
	if unknown["modelID"] != "" || unknown["mode"] != nil || unknown["tokens"] != nil || unknown["permission"] != nil {
		t.Fatal(unknown)
	}
}

func TestPolicyDefaultNeedsConfirmationWithinHostLimit(t *testing.T) {
	h := policyHost(t)
	snap := h.store().Snapshot()
	q := request{Version: snap.Version, Document: snap.Document, Decision: "confirm"}
	q.Document.Preferences.Permission = settings.PermissionFull
	if err := h.checkDefaultPermission(q); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	h.mode = core.FullAccess
	q.Decision = ""
	if err := h.checkDefaultPermission(q); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	q.Decision = "confirm"
	if err := h.checkDefaultPermission(q); err != nil {
		t.Fatal(err)
	}
	q.Document.Preferences.Permission = settings.PermissionAuto
	if err := h.checkDefaultPermission(q); err != nil {
		t.Fatal("default reviewer follows the conversation", err)
	}
	q.Document.Catalog.ApprovalModel = "missing"
	if err := h.checkDefaultPermission(q); !errors.Is(err, errApprovalModel) {
		t.Fatal(err)
	}
	q.Document.Catalog.ApprovalModel = "audit"
	if err := h.checkDefaultPermission(q); err != nil {
		t.Fatal(err)
	}
	savePolicy(t, h, func(d *settings.Document) { *d = q.Document })
	q.Decision = ""
	if err := h.checkDefaultPermission(q); !errors.Is(err, settings.ErrConflict) {
		t.Fatal(err)
	}
	q.Version = h.store().Snapshot().Version
	h.mode = core.ReadOnly
	if err := h.checkDefaultPermission(q); err != nil {
		t.Fatal(err)
	}
}

type policyRemote struct{ root string }

func (r policyRemote) Root() string                  { return r.root }
func (policyRemote) Identity() string                { return "fake-ssh" }
func (policyRemote) RepositoryID() string            { return "" }
func (policyRemote) Close() error                    { return nil }
func (policyRemote) Reconnect(context.Context) error { return nil }
func (policyRemote) Run(context.Context, core.ToolContext) (json.RawMessage, error) {
	return nil, core.ErrDenied
}

func policyManager(t *testing.T, h *host, cfg app.Config) (catalog.Workspace, *app.Engine) {
	t.Helper()
	ctx := t.Context()
	m, err := catalog.Open(ctx, catalog.Config{DataDir: t.TempDir(), Engine: cfg, Remote: func(_ context.Context, w catalog.Workspace) (catalog.Remote, error) {
		return policyRemote{root: w.Root}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	h.manager = m
	w, err := m.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	e, err := m.Engine(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	return w, e
}

func TestPolicySwitchSessionAndRejectUnsafeRequests(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	h := policyHost(t)
	h.mode = core.FullAccess
	cfg := h.engineConfig()
	pins := h.models().pins
	requests := make(chan core.Request, 8)
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		requests <- r
		n := int64(432)
		return core.Reply{Text: "ok", Usage: core.Usage{InputTokens: &n}}, nil
	})
	cfg.Models = app.ModelMap{pins["primary"]: model, pins["audit"]: model}
	w, e := policyManager(t, h, cfg)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	q := request{Op: "sessionOptions", WorkspaceID: w.ID, SessionID: s.ID, Version: s.Version}
	change := func(in request, want error) object {
		t.Helper()
		out, err := h.sessionOptions(ctx, e, in)
		if !errors.Is(err, want) {
			t.Fatalf("%+v: want %v, got %v", in, want, err)
		}
		if want == nil {
			if out["sessionVersion"] != in.Version+1 {
				t.Fatal(out)
			}
			q.Version++
		}
		return out
	}
	chat := func(wantTools bool) {
		t.Helper()
		s, err = e.Sessions().Get(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := s.Chat(ctx, "message"); err != nil || res.State != "Succeeded" {
			t.Fatal(res, err)
		}
		if r := <-requests; (len(r.Tools) != 0) != wantTools {
			t.Fatal(r.Tools)
		}
		q.Version = s.Version
	}
	change(q, core.ErrInvalid)
	bad := q
	bad.Permission = "other"
	change(bad, core.ErrInvalid)
	bad = q
	bad.ModelID = "off"
	change(bad, settings.ErrModelNotFound)
	bad = q
	bad.Mode = "other"
	change(bad, core.ErrInvalid)
	q.Permission = settings.PermissionFull
	change(q, core.ErrDenied)
	q.Permission = settings.PermissionAuto
	change(q, core.ErrDenied)
	q.Decision = "confirm"
	stale := q
	if out := change(q, nil); out["permission"] != settings.PermissionAuto || out["mode"] != settings.ModeProject || out["modelID"] != "primary" {
		t.Fatal(out)
	}
	savePolicy(t, h, func(d *settings.Document) {
		d.Preferences.Permission = settings.PermissionFull
		d.Preferences.Mode = settings.ModeHistory
		d.Catalog.ApprovalModel = "audit"
	})
	change(stale, core.ErrConflict)
	q.Permission, q.Decision, q.Mode = "", "", settings.ModeFresh
	change(q, nil)
	chat(false)
	q.Mode = settings.ModeHistory
	if out := change(q, nil); out["tokens"] != 432 || out["permission"] != settings.PermissionAuto {
		t.Fatal(out)
	}
	chat(true)
	q.Mode, q.ModelID = "", "audit"
	if out := change(q, nil); out["tokens"] != nil || out["mode"] != settings.ModeHistory || out["permission"] != settings.PermissionAuto || out["modelID"] != "audit" {
		t.Fatal(out)
	}
	chat(false)
	q.ModelID, q.Permission, q.Decision = "primary", settings.PermissionFull, "confirm"
	if out := change(q, nil); out["permission"] != settings.PermissionFull {
		t.Fatal(out)
	}
	chat(true)
	q.Permission, q.ModelID, q.Decision = settings.PermissionReadOnly, "", ""
	change(q, nil)
	savePolicy(t, h, func(d *settings.Document) {
		for i := range d.Preferences.Roles {
			if d.Preferences.Roles[i].ID == "main" {
				d.Preferences.Roles[i].Limit = settings.PermissionReadOnly
			}
		}
	})
	q.Permission = settings.PermissionReadWrite
	change(q, core.ErrDenied)
	foreign, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	q.SessionID, q.Version = foreign.ID, foreign.Version
	change(q, core.ErrDenied)
}

func TestPolicyElevatedDefaultsStayLocal(t *testing.T) {
	h := policyHost(t)
	h.mode = core.FullAccess
	ctx := t.Context()
	w, e := policyManager(t, h, h.engineConfig())
	remote, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: "/work", Host: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Preferences.Permission = settings.PermissionFull })
	for scope, want := range map[string]core.AccessMode{w.ID: core.FullAccess, remote.ID: core.WorkspaceWrite, w.ProjectID: core.WorkspaceWrite} {
		cfg, err := h.sessionDefaults(ctx, scope)
		if err != nil || cfg.Mode != want || h.sessionMode() != core.WorkspaceWrite || !slices.Contains(cfg.Toolset.Names(), "write_file") {
			t.Fatal(scope, cfg, err)
		}
		if cfg.Delegates[0].Mode != core.WorkspaceWrite || cfg.Delegates[1].Mode != core.ReadOnly {
			t.Fatal(cfg.Delegates)
		}
	}
	if _, err := h.sessionOptions(ctx, e, request{WorkspaceID: remote.ID, SessionID: "remote", Version: 1, Permission: settings.PermissionFull, Decision: "confirm"}); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Preferences.Permission = settings.PermissionAuto })
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
	if err != nil || s.AccessMode != core.AutoApprove || s.ApprovalModelID != "" {
		t.Fatal(s, err)
	}
}

func TestPolicyReviewsFollowLiveApprovalBinding(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	h := policyHost(t)
	h.mode = core.FullAccess
	savePolicy(t, h, func(d *settings.Document) {
		d.Preferences.Permission = settings.PermissionAuto
		d.Catalog.ApprovalModel, d.Catalog.ToolModel = "audit", "helper"
		p := &d.Catalog.Providers[0]
		p.Models = append(p.Models, settings.Model{ID: "next", Request: "next-chat", Kind: settings.KindChat, Enabled: true, Tools: true},
			settings.Model{ID: "review2", Request: "other", Kind: settings.KindChat, Enabled: true},
			settings.Model{ID: "helper", Request: "other-helper", Kind: settings.KindChat, Enabled: true})
	})
	pins := h.models().pins
	var executions, helpers, approvals atomic.Int32
	cfg := h.engineConfig()
	cfg.Root = t.TempDir()
	cfg.Runner = core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		if tc.Mode != core.AutoApprove {
			return nil, core.ErrDenied
		}
		executions.Add(1)
		return json.RawMessage(`{"ok":true}`), nil
	})
	write, _ := core.BuiltinTool("write_file")
	reviewer := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if len(r.Tools) != 0 || len(r.Instructions) != 1 || r.Instructions[0].ID != "app.approval-review" {
			return core.Reply{}, core.ErrDenied
		}
		approvals.Add(1)
		return core.Reply{Text: `{"decision":"allow","risk":"low","reason":"local write"}`}, nil
	})
	chat := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if len(r.Tools) == 0 {
			return reviewer.Generate(ctx, r)
		}
		if r.Messages[len(r.Messages)-1].Role == "tool" {
			return core.Reply{Text: "done"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{{CallID: "write", Tool: write.Ref, Args: json.RawMessage(`{"path":"test.txt","content":"hello"}`)}}}, nil
	})
	cfg.Models = app.ModelMap{
		pins["primary"]: chat, pins["next"]: chat,
		pins["audit"]: reviewer, pins["review2"]: reviewer,
		pins["helper"]: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			helpers.Add(1)
			return core.Reply{}, core.ErrDenied
		}),
	}
	e, err := app.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "workspace"})
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string, count int32) {
		t.Helper()
		res, err := s.Chat(ctx, "write")
		if err != nil || res.State != "Succeeded" {
			t.Fatal(res, err)
		}
		audit, err := e.ApprovalReviews(ctx, res.RunID, app.Page{})
		if err != nil || len(audit.Items) != 1 || audit.Items[0].ModelID != pins[want] || executions.Load() != count || approvals.Load() != count || helpers.Load() != 0 {
			t.Fatal(audit, err, executions.Load(), approvals.Load(), helpers.Load())
		}
		if want == "" && audit.Items[0].FailureReason != "unavailable" {
			t.Fatal(audit)
		}
	}
	check("audit", 1)
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.ApprovalModel = "review2" })
	check("review2", 2)
	if _, err := s.SetApprovalModel(ctx, pins["audit"], app.Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.ApprovalModel = "" })
	check("audit", 3)
	if _, err := s.SetApprovalModel(ctx, "", app.Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	check("primary", 4)
	// The default for new conversations cannot redirect reviews in this one.
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.DefaultModel = "audit" })
	check("primary", 5)
	switchChat := func(id string) {
		t.Helper()
		if _, err := e.ChangeSession(ctx, app.SessionChange{WorkspaceID: s.Scope, SessionID: s.ID, Version: s.Version, ModelID: id}); err != nil {
			t.Fatal(err)
		}
		s, err = e.Sessions().Get(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	switchChat("next")
	check("next", 6)
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.ApprovalModel = "audit" })
	switchChat("primary")
	check("audit", 7)
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[0].Models[1].Enabled = false })
	check("", 7)
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.ApprovalModel = "" })
	check("primary", 8)
}
