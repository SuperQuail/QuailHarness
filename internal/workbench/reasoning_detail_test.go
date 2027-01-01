package workbench

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/core"
)

func TestReasoningDetail(t *testing.T) {
	ctx := t.Context()
	h := policyHost(t)
	cfg := h.engineConfig()
	full := strings.Repeat("核对中文边界", 1200) + "末尾数据"
	inline := strings.Repeat("a", reasoningInlineLimit)
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		reply := core.Reply{Text: "done", ReasoningSummary: full, ReasoningKind: "thinking"}
		switch req.Messages[len(req.Messages)-1].Text {
		case "summary":
			reply.ReasoningKind = ""
		case "exact":
			reply.ReasoningSummary = inline
		}
		return reply, nil
	})
	cfg.Models = app.ModelMap{h.models().pins["primary"]: model}
	w, e := policyManager(t, h, cfg)
	var err error
	h.bot, err = bot.Open(ctx, bot.Config{DataDir: t.TempDir(), Targets: h.targets, Engine: h.engine})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.bot.Close() })
	start := func(scope, input string) request {
		t.Helper()
		s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: scope})
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.Chat(ctx, input)
		if err != nil || result.State != "Succeeded" {
			t.Fatal(result.State, err)
		}
		return request{Op: "reasoningDetail", WorkspaceID: w.ID, SessionID: s.ID, RunID: result.RunID}
	}
	detail := func(q request, kind, text string) request {
		t.Helper()
		v, err := h.call(ctx, request{Op: "messages", WorkspaceID: q.WorkspaceID, SessionID: q.SessionID}, nil)
		if err != nil {
			t.Fatal(err)
		}
		rows := v["activity"].([]object)
		if len(rows) != 1 || rows[0]["kind"] != "summary" || rows[0]["reasoningKind"] != kind {
			t.Fatal("unexpected reasoning row")
		}
		preview := rows[0]["summary"].(string)
		if len(text) > reasoningInlineLimit {
			if rows[0]["summaryTruncated"] != true || rows[0]["truncated"] != nil || len(preview) > reasoningInlineLimit ||
				!utf8.ValidString(preview) || !strings.HasSuffix(preview, "…") || strings.Contains(preview, "末尾数据") {
				t.Fatal("history must return only a marked UTF-8 preview")
			}
		} else if preview != text || rows[0]["summaryTruncated"] != nil {
			t.Fatal("inline reasoning changed")
		}
		q.TurnID = rows[0]["turnID"].(string)
		out, err := h.call(ctx, q, nil)
		if err != nil || out["text"] != text || out["reasoningKind"] != kind || len(out) != 2 {
			t.Fatalf("incorrect reasoning detail: %v", err)
		}
		return q
	}
	deny := func(q request) {
		t.Helper()
		if v, err := h.call(ctx, q, nil); err == nil || v != nil {
			t.Fatal("leaked another target's detail")
		}
	}
	q := detail(start(w.ID, "long"), "thinking", full)
	other := detail(start(w.ID, "summary"), "", full)
	detail(start(w.ID, "exact"), "thinking", inline)
	for i := range 4 {
		bad := q
		switch i {
		case 0:
			bad.WorkspaceID = "missing"
		case 1:
			bad.SessionID = other.SessionID
		case 2:
			bad.RunID = other.RunID
		case 3:
			bad.TurnID = other.TurnID
		}
		deny(bad)
	}
	foreign := start(w.ProjectID, "foreign")
	foreign.TurnID = q.TurnID
	if _, err := h.call(ctx, foreign, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("unbound project scope: %v", err)
	}
	reply, err := h.bot.Send(ctx, bot.Request{Key: "reasoning", Text: "check", WorkspaceID: w.ID, Mode: core.WorkspaceWrite})
	if err != nil || len(reply.Items) != 1 || reply.Items[0].RunID == "" {
		t.Fatal("dispatch", err, reply.Items)
	}
	item := reply.Items[0]
	if result, err := e.Runs().Wait(ctx, item.RunID); err != nil || result.State != "Succeeded" {
		t.Fatal(result.State, err)
	}
	dispatched := detail(request{Op: "reasoningDetail", WorkspaceID: w.ID, SessionID: item.SessionID, RunID: item.RunID}, "thinking", full)
	h.mode = core.ReadOnly // The change of grant hides the old dispatch.
	deny(dispatched)
}
