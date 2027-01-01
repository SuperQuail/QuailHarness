package app

import (
	"context"
	"errors"
	"testing"

	"github.com/superquail/quailharness/core"
)

// approvalModelTestStub makes the resolved model observable without a network
// call or comparing function values.
type approvalModelTestStub struct{ ID string }

func (m *approvalModelTestStub) Generate(context.Context, core.Request) (core.Reply, error) {
	return core.Reply{Text: m.ID}, nil
}

func approvalModelTestResolver(ids ...string) ModelResolverFunc {
	return func(_ context.Context, id string) (core.LanguageModel, error) {
		for _, known := range ids {
			if id == known {
				return &approvalModelTestStub{ID: id}, nil
			}
		}
		return nil, core.ErrNotFound
	}
}

func approvalModelForTest(ctx context.Context, e *Engine, sessionID string) (core.LanguageModel, string, error) {
	hostModel := e.approvalHostModel()
	var binding ApprovalBinding
	err := e.store.View(ctx, func(r Reader) error {
		session, err := get[sessionRow](r, "sessions", sessionID)
		if err != nil {
			return err
		}
		return e.bindReviewer(r, session, hostModel, &binding)
	})
	if err != nil {
		return nil, "", err
	}
	model, err := e.resolveReviewer(ctx, binding.ModelID)
	return model, binding.ModelID, err
}

func approvalModelTestID(t *testing.T, e *Engine, sessionID string) string {
	t.Helper()
	m, id, err := approvalModelForTest(t.Context(), e, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := m.Generate(t.Context(), core.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != id {
		t.Fatalf("resolved model %q answered as %q", id, reply.Text)
	}
	return id
}

func TestApprovalModelSettingResolution(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{ModelID: "mock/demo", Models: approvalModelTestResolver("approval-a", "approval-b", "chat-a")})
	s := mustCreate(t, e, SessionConfig{})

	if _, id, err := approvalModelForTest(ctx, e, s.ID); !errors.Is(err, core.ErrNotFound) || id != "" {
		t.Fatalf("unconfigured approval model = %q, %v", id, err)
	}
	// A chat binding, a configured main model and a scoped approval binding
	// must not satisfy the global approval purpose.
	if _, err := e.Models().Bind(ctx, Binding{Scope: "", Purpose: "chat", ModelID: "chat-a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Models().Bind(ctx, Binding{Scope: "elsewhere", Purpose: PurposeApproval, ModelID: "approval-b"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approvalModelForTest(ctx, e, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("approval resolution did not require the global approval binding: %v", err)
	}

	rec, err := e.Models().Bind(ctx, Binding{Scope: "", Purpose: PurposeApproval, ModelID: "approval-a"})
	if err != nil || rec.State != "Applied" {
		t.Fatal(rec, err)
	}
	if id := approvalModelTestID(t, e, s.ID); id != "approval-a" {
		t.Fatalf("global approval model = %q", id)
	}

	version := s.Version
	rec, err = s.SetApprovalModel(ctx, "approval-b", Expect(version))
	if err != nil || rec.State != "Applied" || rec.Version != version+1 || s.Version != rec.Version || s.ApprovalModelID != "approval-b" {
		t.Fatal(rec, err, s.SessionInfo)
	}
	if id := approvalModelTestID(t, e, s.ID); id != "approval-b" {
		t.Fatalf("session approval model = %q", id)
	}

	rec, err = s.SetApprovalModel(ctx, "", Expect(s.Version))
	if err != nil || rec.Version != version+2 || s.ApprovalModelID != "" {
		t.Fatal(rec, err, s.SessionInfo)
	}
	if id := approvalModelTestID(t, e, s.ID); id != "approval-a" {
		t.Fatalf("cleared approval override resolved %q", id)
	}
}

func TestApprovalModelSettingValidation(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{ModelID: "mock/demo", Models: approvalModelTestResolver("approval-a")})
	s := mustCreate(t, e, SessionConfig{})
	before := s.Version

	if _, err := s.SetApprovalModel(ctx, "missing", Expect(before)); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown approval model: %v", err)
	}
	if _, err := s.SetApprovalModel(ctx, "approval-a"); !errors.Is(err, core.ErrVersionRequired) {
		t.Fatalf("missing expected version: %v", err)
	}
	if _, err := s.SetApprovalModel(ctx, "approval-a", Expect(before+1)); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("stale expected version: %v", err)
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.Version != before || row.ApprovalModelID != "" {
		t.Fatalf("rejected settings changed the session: %+v, %v", row.SessionInfo, err)
	}

	if _, err := s.SetApprovalModel(ctx, "", Expect(before)); err != nil {
		t.Fatalf("clearing an absent override: %v", err)
	}
	if s.Version != before+1 || s.ApprovalModelID != "" {
		t.Fatalf("clear did not advance the session version: %+v", s.SessionInfo)
	}
}

func TestApprovalModelSettingForkAndReopen(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	cfg := Config{DataDir: dir, ModelID: "mock/demo", Models: approvalModelTestResolver("approval-a", "approval-b")}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.SetApprovalModel(ctx, "approval-a", Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Chat(ctx, "hello"); err != nil {
		t.Fatal(err)
	}
	xs, err := s.Messages(ctx, Page{})
	if err != nil || len(xs.Items) == 0 {
		t.Fatal(xs, err)
	}
	branch, err := s.Fork(ctx, xs.Items[len(xs.Items)-1].ForkPoint)
	if err != nil {
		t.Fatal(err)
	}
	if branch.ApprovalModelID != "approval-a" {
		t.Fatalf("fork did not inherit the approval model: %+v", branch.SessionInfo)
	}
	if id := approvalModelTestID(t, e, branch.ID); id != "approval-a" {
		t.Fatalf("fork approval model = %q", id)
	}
	if _, err := e.Models().Bind(ctx, Binding{Scope: "", Purpose: PurposeApproval, ModelID: "approval-b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	e = mustOpen(t, cfg)
	again, err := e.Sessions().Get(ctx, s.ID)
	if err != nil || again.ApprovalModelID != "approval-a" || again.Version != s.Version {
		t.Fatalf("reopened session = %+v, %v", again, err)
	}
	if id := approvalModelTestID(t, e, again.ID); id != "approval-a" {
		t.Fatalf("reopened approval model = %q", id)
	}
	page, err := e.Sessions().List(ctx, "", Page{})
	if err != nil || len(page.Items) != 2 {
		t.Fatal(page, err)
	}
	for _, item := range page.Items {
		if item.ID == s.ID && item.ApprovalModelID != "approval-a" || item.ID == branch.ID && item.ApprovalModelID != "approval-a" {
			t.Fatalf("listed session lost the approval model: %+v", item)
		}
	}
	if _, err = again.SetApprovalModel(ctx, "", Expect(again.Version)); err != nil {
		t.Fatal(err)
	}
	if id := approvalModelTestID(t, e, again.ID); id != "approval-b" {
		t.Fatalf("cleared approval override resolved %q", id)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	e = mustOpen(t, cfg)
	cleared, err := e.Sessions().Get(ctx, s.ID)
	if err != nil || cleared.ApprovalModelID != "" {
		t.Fatalf("reopened cleared session = %+v, %v", cleared, err)
	}
	if id := approvalModelTestID(t, e, cleared.ID); id != "approval-b" {
		t.Fatalf("reopened cleared approval model = %q", id)
	}
	session, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || session.ApprovalModelRevision != 2 {
		t.Fatalf("reopened session reviewer revision=%d, %v", session.ApprovalModelRevision, err)
	}
	global, err := read[modelBindingRow](ctx, e, "model_bindings", bindingKey("", PurposeApproval))
	if err != nil || global.ApprovalModelRevision != 1 {
		t.Fatalf("reopened global reviewer revision=%d, %v", global.ApprovalModelRevision, err)
	}
}
