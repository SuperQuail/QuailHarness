package app_test

import (
	"context"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func TestForkInheritsOnlyEarlierCompactionAfterRestart(t *testing.T) {
	for _, edit := range []bool{false, true} {
		name := "unchanged"
		if edit {
			name = "later edit"
		}
		t.Run(name, func(t *testing.T) { checkBranch(t, edit) })
	}
}

func checkBranch(t *testing.T, edit bool) {
	ctx := t.Context()
	long := strings.Repeat("长", 500)
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if len(r.Instructions) == 1 && r.Instructions[0].ID == "core.compaction" {
			if strings.Contains(r.Messages[0].Text, "first summary") {
				return core.Reply{Text: "later summary"}, nil
			}
			return core.Reply{Text: "first summary"}, nil
		}
		last := r.Messages[len(r.Messages)-1].Text
		if last == "check" {
			if len(r.Messages) != 6 || !strings.Contains(r.Messages[0].Text, "first summary") || r.Messages[4].Text != long {
				return core.Reply{}, core.ErrConflict
			}
			return core.Reply{Text: "ok"}, nil
		}
		return core.Reply{Text: long}, nil
	})
	cfg := app.Config{Model: model, DataDir: t.TempDir()}
	open := func() *app.Engine {
		e, err := app.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		return e
	}
	e := open()
	s, err := e.Session(ctx, "source")
	if err != nil {
		t.Fatal(err)
	}
	var point core.ForkPoint
	for i := range 4 {
		result, err := s.Chat(ctx, "next")
		if err != nil || result.State != "Succeeded" {
			t.Fatal(result, err)
		}
		if i == 2 {
			point = result.Message.ForkPoint
		}
		if i == 1 || i == 3 {
			if _, err = e.Context().Compact(ctx, s.ID, app.Expect(s.Version)); err != nil {
				t.Fatal(err)
			}
			s, err = e.Sessions().Get(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	s, err = e.Sessions().Get(ctx, "source")
	if err != nil {
		t.Fatal(err)
	}
	if edit {
		// Revising the last turn invalidates the newer compaction only.
		source, err := s.Messages(ctx, app.Page{})
		if err != nil || len(source.Items) != 8 {
			t.Fatal(err)
		}
		lastInput := source.Items[6]
		if _, err := e.EditMessage(ctx, s.ID, lastInput.ID, "revised", app.Expect(lastInput.ForkPoint.MessageVersion)); err != nil {
			t.Fatal(err)
		}
		s, err = e.Sessions().Get(ctx, "source")
		if err != nil {
			t.Fatal(err)
		}
	}
	branch, err := s.Fork(ctx, point, app.Key("fork"))
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	branch, err = e.Sessions().Get(ctx, branch.ID)
	if err != nil {
		t.Fatal(err)
	}
	history, err := branch.Messages(ctx, app.Page{})
	if err != nil || len(history.Items) != 6 || history.Items[1].Text != long {
		t.Fatal(err)
	}
	result, err := branch.Chat(ctx, "check")
	if err != nil || result.Text != "ok" {
		t.Fatal(result, err)
	}
}

func TestHostHistoryDoesNotAliasRunReceipts(t *testing.T) {
	ctx := t.Context()
	original := []core.Message{{Role: "user", Text: "before", Parts: []core.Part{{Kind: "text", Text: "before"}}}}
	history := app.HistoryFuncs{
		Load: func(context.Context, string) ([]core.Message, error) { return original, nil },
		Save: func(_ context.Context, _ string, delta []core.Message) error {
			delta[1].Text = "host changed result"
			delta[1].Parts[0].Text = "host changed part"
			return nil
		},
	}
	e, err := app.New(core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: "reply"}, nil
	}), app.WithHistory(history))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Session(ctx, "external")
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Messages(ctx, app.Page{})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	page.Items[0].Text = "edited"
	page.Items[0].Parts[0].Text = "edited"
	if original[0].Text != "before" || original[0].Parts[0].Text != "before" {
		t.Fatal("read result aliases the host transcript")
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.Message.Text != "reply" || len(r.Message.Parts) != 1 || r.Message.Parts[0].Text != "reply" {
		t.Fatal(r, err)
	}
}
