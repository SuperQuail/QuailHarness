package app

import (
	"context"
	"errors"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestSessionOptionsPersistAndKeepHistoryAndReviewer(t *testing.T) {
	ctx := integrationContext(t)
	cfg := Config{
		DataDir: t.TempDir(), Root: t.TempDir(), ModelID: "first", Mode: core.FullAccess,
		Toolset: toolset.Coding().With(toolset.Delegation),
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			return core.Reply{Text: "one", Usage: costUsage(321, 2, 0)}, nil
		}),
		Models: ModelMap{"review": answerModel("review"), "second": core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			if len(req.Tools) != 0 || len(req.Messages) != 3 || req.Messages[0].Text != "before" || req.Messages[1].Text != "one" {
				return core.Reply{}, core.ErrInvalid
			}
			return core.Reply{Text: "two"}, nil
		})},
	}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "workspace", Title: "title", ReferenceMode: "project", Mode: core.WorkspaceWrite})
	if _, err := s.SetApprovalModel(ctx, "review", Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Chat(ctx, "before"); err != nil || result.Text != "one" {
		t.Fatal(result, err)
	}
	page, err := e.Sessions().List(ctx, s.Scope, Page{})
	if err != nil || len(page.Items) != 1 || page.Items[0].ContextTokens != 321 || page.Items[0].AccessMode != core.WorkspaceWrite || page.Items[0].ReferenceMode != "project" {
		t.Fatal(page, err)
	}
	v := page.Items[0].Version
	options := SessionConfig{Mode: core.ReadOnly, Toolset: toolset.None(), ModelID: "second", ReferenceMode: "fresh"}
	if rec, err := s.SetOptions(ctx, options, Expect(v)); err != nil || rec.Version != v+1 || s.Version != v+1 {
		t.Fatal(rec, s.SessionInfo, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	again, err := e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.ModelID != "second" || again.ReferenceMode != "fresh" || again.AccessMode != core.ReadOnly || again.ApprovalModelID != "review" || again.Title != "title" || again.Scope != "workspace" || again.Version != v+1 {
		t.Fatal(again.SessionInfo)
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.ContextAnchor != nil || len(row.Main)+len(row.Allowed)+len(row.Roles) != 0 {
		t.Fatal(row, err)
	}
	page, err = e.Sessions().List(ctx, "", Page{})
	if err != nil || len(page.Items) != 1 || page.Items[0] != again.SessionInfo || again.ContextTokens != 0 {
		t.Fatal(page, again.SessionInfo, err)
	}
	if result, err := again.Chat(ctx, "after"); err != nil || result.Text != "two" {
		t.Fatal(result, err)
	}
}

func TestSessionOptionsTransactionalGuards(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{Model: answerModel("ok"), Root: t.TempDir(), Mode: core.WorkspaceWrite, Toolset: toolset.Coding().With(toolset.Delegation)})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	next := SessionConfig{ModelID: s.ModelID, Mode: core.ReadOnly, Toolset: toolset.ReadOnly()}
	denied := func(want error, cfg SessionConfig, opts ...Option) {
		t.Helper()
		if _, err := s.SetOptions(ctx, cfg, opts...); !errors.Is(err, want) {
			t.Fatalf("want %v, got %v", want, err)
		}
	}
	denied(core.ErrVersionRequired, next)
	denied(core.ErrConflict, next, Expect(s.Version+1))
	bad := next
	bad.Mode = core.FullAccess
	denied(core.ErrDenied, bad, Expect(s.Version))
	bad = next
	bad.Toolset = toolset.Of(toolset.MemoryRead)
	denied(core.ErrDenied, bad, Expect(s.Version))
	bad = next
	bad.Toolset = bad.Toolset.With(toolset.Delegation)
	bad.Delegates = []Delegate{{Name: "worker", When: "Work.", Mode: core.WorkspaceWrite}}
	denied(core.ErrDenied, bad, Expect(s.Version))
	bad = next
	bad.ModelID = "unbound"
	denied(core.ErrNotFound, bad, Expect(s.Version))
	if _, err := e.Policy().Set(ctx, s.Scope, core.ReadOnly); err != nil {
		t.Fatal(err)
	}
	bad = next
	bad.Mode = core.WorkspaceWrite
	denied(core.ErrDenied, bad, Expect(s.Version))
	page, err := e.Sessions().List(ctx, "", Page{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Version != 1 || page.Items[0].AccessMode != core.ReadOnly {
		t.Fatal(page, err)
	}
	if _, err := s.SetOptions(ctx, next, Expect(1)); err != nil {
		t.Fatal(err)
	}
	denied(core.ErrConflict, next, Expect(1))
	bot := botDispatch("dispatch", "read", core.ReadOnly)
	bot.Scope = bot.WorkspaceID
	r, err := e.StartBotSession(ctx, bot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Runs().Wait(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	s, err = e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	denied(core.ErrDenied, next, Expect(s.Version))
}

func TestSessionOptionsUnknownScopeDoesNotGrantTools(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{Root: t.TempDir(), Model: answerModel("ok"), Mode: core.WorkspaceWrite, Toolset: toolset.Coding()})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace", Toolset: toolset.None()})
	next := SessionConfig{Mode: core.WorkspaceWrite, ModelID: "mock/demo", Toolset: toolset.Coding()}
	if _, err := s.SetOptions(context.WithValue(ctx, childIdentity{}, "worker"), next, Expect(s.Version)); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	for _, scope := range []string{"", "project"} {
		next.ReferenceMode = scope
		if _, err := s.SetOptions(ctx, next, Expect(s.Version)); err != nil {
			t.Fatal(err)
		}
		row, err := read[sessionRow](ctx, e, "sessions", s.ID)
		if err != nil || row.ModelID != "mock/demo" || containsTool(row.Main, "write_file") != (scope != "") || row.ReferenceMode != scope {
			t.Fatal(row, err)
		}
	}
}

func TestSessionOptionsRejectBusyAndConcurrentUpdate(t *testing.T) {
	ctx := integrationContext(t)
	started, release := make(chan struct{}), make(chan struct{})
	e := mustOpen(t, Config{Model: core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		close(started)
		select {
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		case <-release:
			return core.Reply{Text: "ok"}, nil
		}
	})})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	r, err := s.Send(ctx, "wait")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	next := SessionConfig{ModelID: s.ModelID, Mode: core.ReadOnly, Toolset: toolset.None()}
	if _, err := s.SetOptions(ctx, next, Expect(s.Version)); !errors.Is(err, core.ErrBusy) {
		t.Fatal(err)
	}
	close(release)
	if _, err := e.Runs().Wait(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, ref := range []string{"project", "fresh"} {
		h, err := e.Sessions().Get(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			c := next
			c.ReferenceMode = ref
			_, err := h.SetOptions(ctx, c, Expect(s.Version))
			results <- err
		}()
	}
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, core.ErrConflict) || b == nil && errors.Is(a, core.ErrConflict)) {
		t.Fatal(a, b)
	}
}

func TestSessionOptionsDynamicApprovalBinding(t *testing.T) {
	ctx := t.Context()
	binding := "first"
	e := mustOpen(t, Config{ModelID: "chat", Models: approvalModelTestResolver("chat", "first", "second", "local"),
		ApprovalModelID: func() string { return binding }})
	s := mustCreate(t, e, SessionConfig{})
	if _, err := e.Models().Bind(ctx, Binding{Purpose: PurposeApproval, ModelID: "local"}); err != nil {
		t.Fatal(err)
	}
	if id := approvalModelTestID(t, e, s.ID); id != "first" {
		t.Fatal(id)
	}
	binding = "second"
	if id := approvalModelTestID(t, e, s.ID); id != "second" {
		t.Fatal(id)
	}
	if _, err := s.SetApprovalModel(ctx, "first", Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	binding = ""
	if id := approvalModelTestID(t, e, s.ID); id != "first" {
		t.Fatal(id)
	}
	if _, err := s.SetApprovalModel(ctx, "", Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	if _, id, err := approvalModelForTest(ctx, e, s.ID); id != "" || !errors.Is(err, core.ErrNotFound) {
		t.Fatal(id, err)
	}
}
