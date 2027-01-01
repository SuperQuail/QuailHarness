package workbench

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

type workbenchEffortModel struct{ core.ModelFunc }

func (workbenchEffortModel) SupportsReasoningEffort(s string) bool { return s == "low" || s == "high" }

func TestRunModelSessionOptions(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	h := policyHost(t)
	savePolicy(t, h, func(d *settings.Document) {
		p := &d.Catalog.Providers[0]
		p.Models[0].Reasoning, p.Models[0].ReasoningLevels = true, []string{"low", "high"}
		p.Models = append(p.Models, settings.Model{ID: "next", Request: "new", Kind: settings.KindChat,
			Enabled: true, Tools: true, Reasoning: true, ReasoningLevels: []string{"low"}})
	})
	pins := h.models().pins
	cfg := h.engineConfig()
	started := make(chan struct{}, 1)
	requests := make(chan core.Request, 2)
	cfg.Models = app.ModelMap{
		pins["primary"]: workbenchEffortModel{func(ctx context.Context, _ core.Request) (core.Reply, error) {
			started <- struct{}{}
			<-ctx.Done()
			return core.Reply{}, ctx.Err()
		}},
		pins["next"]: workbenchEffortModel{func(_ context.Context, req core.Request) (core.Reply, error) {
			requests <- req
			return core.Reply{Text: "new model"}, nil
		}},
		pins["audit"]: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			t.Error("unexpected model fallback")
			return core.Reply{}, core.ErrDenied
		}),
	}
	w, e := policyManager(t, h, cfg)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID, Title: "existing"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetApprovalModel(ctx, pins["audit"], app.Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	r, err := s.Send(ctx, "original")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	q := request{Op: "sessionOptions", WorkspaceID: w.ID, SessionID: s.ID, RunID: r.ID,
		Version: s.Version, ModelID: "primary", ReasoningEffort: new("high")}
	change := func(in request, want error) object {
		t.Helper()
		out, err := h.call(ctx, in, nil)
		if !errors.Is(err, want) {
			t.Fatalf("want %v, got %v (%v)", want, err, out)
		}
		return out
	}
	bad := q
	bad.Version = r.Version
	change(bad, core.ErrConflict)
	bad = q
	bad.RunID = "wrong"
	change(bad, core.ErrConflict)
	bad = q
	bad.RunID = ""
	change(bad, core.ErrBusy)
	bad = q
	bad.Mode = settings.ModeFresh
	change(bad, core.ErrDenied)
	bad = q
	bad.Permission, bad.Decision = settings.PermissionFull, "confirm"
	change(bad, core.ErrDenied)
	bad = q
	bad.ModelID, bad.ReasoningEffort = "audit", nil
	change(bad, app.ErrModelTools)
	bad.ModelID = "off"
	change(bad, settings.ErrModelNotFound)
	bad = q
	bad.ReasoningEffort = new("medium")
	change(bad, app.ErrModelEffort)
	if current, err := e.Runs().Status(ctx, r.ID); err != nil || current.Version != r.Version || current.State != "Running" {
		t.Fatal("rejected request changed run", current, err)
	}
	fields := change(q, nil)
	if fields["sessionVersion"] != q.Version+1 || fields["runVersion"] != r.Version+1 || fields["reasoningEffort"] != "high" || fields["modelID"] != "primary" {
		t.Fatal(fields)
	}
	change(q, core.ErrConflict)
	version := fields["runVersion"].(int64)
	q.Version = fields["sessionVersion"].(int64)
	q.ModelID, q.ReasoningEffort = "next", nil
	change(q, app.ErrModelEffort)
	q.ReasoningEffort = new("low")
	fields = change(q, nil)
	if fields["id"] != s.ID || fields["sessionVersion"] != q.Version+1 || fields["runID"] != r.ID || fields["runVersion"] != version+1 ||
		fields["modelID"] != "next" || fields["reasoningEffort"] != "low" || fields["permission"] != settings.PermissionReadWrite || fields["mode"] != settings.ModeProject {
		t.Fatal("incomplete receipt", fields)
	}
	if current, err := e.Runs().Status(ctx, r.ID); err != nil || current.State != "Running" || current.Version != fields["runVersion"] {
		t.Fatal(current, err)
	}
	if _, err := h.call(ctx, request{Op: "runControl", WorkspaceID: w.ID, RunID: r.ID, Key: "stop", Action: "cancel", Version: fields["runVersion"].(int64)}, nil); err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Cancelled" {
		t.Fatal(result, err)
	}
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil || s.Version != fields["sessionVersion"] || s.ModelID != pins["next"] || s.ApprovalModelID != pins["audit"] {
		t.Fatal(s, err)
	}
	if result, err := s.Chat(ctx, "new message"); err != nil || result.RunID == r.ID || result.State != "Succeeded" || result.Text != "new model" {
		t.Fatal(result, err)
	}
	first := <-requests
	if first.ReasoningEffort != "low" || len(first.Tools) == 0 || len(first.Messages) != 3 || first.Messages[0].Text != "original" ||
		first.Messages[1].Role != "assistant" || !strings.Contains(first.Messages[1].Text, "User stopped") || first.Messages[2].Text != "new message" {
		t.Fatal(first)
	}
	q.Version = s.Version
	change(q, core.ErrConflict)
	if result, err := s.Chat(ctx, "again"); err != nil || result.Text != "new model" {
		t.Fatal(result, err)
	}
	if next := <-requests; next.ReasoningEffort != "low" || len(next.Messages) != 5 || next.Messages[3].Text != "new model" {
		t.Fatal(next)
	}
	q.RunID, q.Version, q.ReasoningEffort = "", s.Version, new("")
	if idle := change(q, nil); idle["runID"] != nil || idle["runVersion"] != nil || idle["reasoningEffort"] != nil || idle["modelID"] != "next" {
		t.Fatal("idle protocol changed", idle)
	}
}

func TestRunModelDesktopErrors(t *testing.T) {
	for err, hint := range map[error]string{
		app.ErrModelContinuation: "原模型", app.ErrModelTools: "工具", app.ErrModelVision: "图片", app.ErrModelEffort: "思考等级",
		errSessionModelConflict: "刷新", errSessionModelBusy: "稍后", errSessionModelPolicy: "只能",
	} {
		status, text := reason(err)
		if status < 400 || !strings.Contains(text, hint) || strings.Contains(text, err.Error()) {
			t.Fatal(err, status, text)
		}
	}
}
