package workbench

import (
	"errors"
	"slices"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func TestSessionReasoningEffort(t *testing.T) {
	ctx := t.Context()
	h := policyHost(t)
	savePolicy(t, h, func(doc *settings.Document) {
		m := &doc.Catalog.Providers[0].Models[0]
		m.Reasoning = true
		m.ReasoningLevels = []string{"low", "HIGH", "low", "max", "invalid"}
		doc.Preferences.ReasoningEffort = "high"
	})
	doc := h.store().Snapshot().Document
	levels := doc.Catalog.Providers[0].Models[0].ReasoningLevels
	if !slices.Equal(levels, []string{"low", "high", "max"}) {
		t.Fatal(levels)
	}
	levels[1] = "invalid"
	_, req, err := (&botChat{host: h}).prepare(ctx, core.Request{Messages: []core.Message{{Role: "user", Text: "hi"}}})
	if err != nil || req.ReasoningEffort != "high" || !req.IncludeReasoningSummary {
		t.Fatal("bot effort or mutable snapshot", req, err)
	}
	w, e := policyManager(t, h, h.engineConfig())
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
	if err != nil || s.ReasoningEffort != "high" {
		t.Fatal(s, err)
	}
	q := request{Op: "sessionOptions", WorkspaceID: w.ID, SessionID: s.ID, Version: s.Version}
	q.ReasoningEffort = new("medium")
	if _, err := h.sessionOptions(ctx, e, q); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal("accepted undeclared level", err)
	}
	for _, level := range []string{"low", "", "high", "max", "switch"} {
		want := level
		q.ReasoningEffort = &level
		if level == "switch" {
			q.ModelID, q.ReasoningEffort, want = "audit", nil, ""
		}
		fields, err := h.sessionOptions(ctx, e, q)
		if err != nil {
			t.Fatal(level, err)
		}
		q.Version++
		got, _ := fields["reasoningEffort"].(string)
		if got != want || fields["sessionVersion"] != q.Version {
			t.Fatal(level, fields)
		}
		page, err := e.Sessions().List(ctx, w.ID, app.Page{})
		if err != nil || len(page.Items) != 1 || page.Items[0].ReasoningEffort != want {
			t.Fatal(level, page, err)
		}
	}
	if h.store().Snapshot().Document.Preferences.ReasoningEffort != "high" {
		t.Fatal("session changed global default")
	}
	savePolicy(t, h, func(doc *settings.Document) { doc.Catalog.DefaultModel = "audit" })
	if h.store().Snapshot().Document.Preferences.ReasoningEffort != "" {
		t.Fatal("incompatible effort survived a change of default model")
	}
}
