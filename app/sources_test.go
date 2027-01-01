package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestSourceRevisionAndAudit(t *testing.T) {
	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			ctx := integrationContext(t)
			cfg := Config{ModelID: "mock/demo"}
			if mode == "sqlite" {
				cfg.DataDir = t.TempDir()
			}
			e := mustOpen(t, cfg)
			source := mustCreate(t, e, SessionConfig{Scope: "team"})
			target := mustCreate(t, e, SessionConfig{Scope: "team"})
			other := mustCreate(t, e, SessionConfig{Scope: "other"})
			for i := 0; i < 2; i++ {
				if r, err := source.Chat(ctx, "v1"); err != nil || r.State != "Succeeded" {
					t.Fatal(r, err)
				}
			}
			xs, err := source.Messages(ctx, Page{})
			if err != nil || len(xs.Items) != 4 {
				t.Fatal(xs, err)
			}
			msg := xs.Items[0]
			run := msg.RunID
			before, err := source.Fork(ctx, msg.ForkPoint)
			if err != nil {
				t.Fatal(err)
			}
			input := SourceGrant{Kind: "message", SessionID: target.ID, SourceSessionID: source.ID, Ref: msg.ID, Purpose: "review"}
			grant, err := e.GrantSource(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			input.SessionID = other.ID
			if _, err = e.GrantSource(ctx, input); !errors.Is(err, core.ErrDenied) {
				t.Fatal(err)
			}
			if _, err = e.ReadSource(ctx, target.ID, grant.ID, "unrelated"); !errors.Is(err, core.ErrDenied) {
				t.Fatal(err)
			}
			if b, err := e.ReadSource(ctx, target.ID, grant.ID, "review"); err != nil || string(b) != "v1" {
				t.Fatal(string(b), err)
			}
			if _, err = e.Context().Compact(ctx, source.ID, Expect(source.Version)); err != nil {
				t.Fatal(err)
			}
			if r, err := e.EditMessage(ctx, source.ID, msg.ID, "v2", Expect(1), Key("edit")); err != nil || r.Version != 2 {
				t.Fatal(r, err)
			}
			if _, err = e.EditMessage(ctx, source.ID, msg.ID, "stale", Expect(1)); !errors.Is(err, core.ErrConflict) {
				t.Fatal(err)
			}
			if _, err = e.ReadSource(ctx, target.ID, grant.ID, "review"); !errors.Is(err, core.ErrConflict) {
				t.Fatal(err)
			}
			if _, err = e.RevokeSource(ctx, grant.ID, Expect(grant.Version)); err != nil {
				t.Fatal(err)
			}
			if _, err = e.ReadSource(ctx, target.ID, grant.ID, "review"); !errors.Is(err, core.ErrDenied) {
				t.Fatal(err)
			}
			if active, err := e.Sources(ctx, target.ID); err != nil || len(active) != 0 {
				t.Fatal(active, err)
			}
			if audits, err := e.Audit(ctx, run, Page{}); err != nil || len(audits.Items) < 4 {
				t.Fatal(audits, err)
			}
			if mode == "sqlite" {
				if err = e.Close(); err != nil {
					t.Fatal(err)
				}
				db := inspectDB(t, cfg.DataDir)
				if n := scalar(t, db, "SELECT revision FROM quail_messages WHERE id=?", messageKey(source.ID, msg)); n != 2 {
					t.Fatalf("revision: %d", n)
				}
				if n := scalar(t, db, "SELECT COUNT(*) FROM quail_records WHERE bucket=?", "revisions:"+source.ID); n != 1 {
					t.Fatalf("archived revision count: %d", n)
				}
				db.Close()
				e = mustOpen(t, cfg)
			}
			for _, q := range []struct{ s, want string }{{source.ID, "v2"}, {before.ID, "v1"}} {
				s, err := e.Session(ctx, q.s)
				if err != nil {
					t.Fatal(err)
				}
				turns, err := s.Messages(ctx, Page{})
				if err != nil || turns.Items[0].Text != q.want {
					t.Fatal(turns, err)
				}
				r, err := s.Chat(ctx, "continue")
				if err != nil || r.State != "Succeeded" {
					t.Fatal(r, err)
				}
			}
		})
	}
}

func TestNestedDelegationDepthAndPersistence(t *testing.T) {
	ctx := integrationContext(t)
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		last := r.Messages[len(r.Messages)-1]
		canSpawn := slices.ContainsFunc(r.Tools, func(d core.ToolDef) bool { return d.Ref.Name == "agent_spawn" })
		if !isChildRequest(r) {
			if !strings.Contains(last.Text, "middle verified") {
				return core.Reply{}, core.ErrInvalid
			}
			return core.Reply{Text: "done"}, nil
		}
		switch r.Messages[0].Text {
		case "leaf":
			if canSpawn || len(r.Messages) != 1 {
				return core.Reply{}, core.ErrDenied
			}
			return core.Reply{Text: "leaf checked"}, nil
		case "middle":
			if !canSpawn {
				return core.Reply{}, core.ErrDenied
			}
			if len(r.Messages) == 1 {
				return core.Reply{Calls: []core.ProposedCall{callForTest("spawn", "agent_spawn", `{"task":"leaf"}`)}}, nil
			}
			if last.Role == "tool" {
				return core.Reply{Text: "draft"}, nil
			}
			if strings.Contains(last.Text, "leaf checked") {
				return core.Reply{Text: "middle verified"}, nil
			}
		}
		return core.Reply{}, core.ErrConflict
	})
	cfg := Config{DataDir: t.TempDir(), Model: model, Toolset: toolset.Of(toolset.Delegation), MaxDepth: 2}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(ctx, "private root", DelegateTo("default", "middle"))
	if err != nil || r.State != "Succeeded" || r.Text != "done" {
		t.Fatal(r, err)
	}
	if d, err := e.Decisions(ctx, r.RunID, Page{}); err != nil || len(d.Items) == 0 {
		t.Fatal(d, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	if n := scalar(t, db, "SELECT count(*) FROM quail_records WHERE bucket='instances'"); n != 2 {
		t.Fatal(n)
	}
	db.Close()
	e = mustOpen(t, cfg)
	if _, err = e.Sessions().Delete(ctx, s.ID, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
}
