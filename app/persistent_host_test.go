package app_test

import (
	"testing"

	"github.com/superquail/quailharness/app"
)

// Exercise the same public boundary an App host uses, including a restart.
func TestPublicPersistentSession(t *testing.T) {
	ctx := t.Context()
	cfg := app.Config{DataDir: t.TempDir(), Model: appModel{prefix: "reply: "}}
	open := func() *app.Engine {
		e, err := app.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := e.Close(); err != nil {
				t.Error(err)
			}
		})
		return e
	}
	e := open()
	session, err := e.Session(ctx, "ticket-7")
	if err != nil {
		t.Fatal(err)
	}
	key := app.Key("ticket-7/question")
	result, err := session.Chat(ctx, "hello", key)
	if err != nil || result.State != "Succeeded" || result.Text != "reply: hello" {
		t.Fatal(result, err)
	}
	other := open()
	view, err := other.Sessions().Get(ctx, session.ID)
	if err != nil || view.Version != session.Version {
		t.Fatal(view, err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}

	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	saved, err := reopened.Runs().Result(ctx, result.RunID)
	if err != nil || saved.Text != result.Text || saved.State != result.State {
		t.Fatal(saved, err)
	}
	restored, err := reopened.Sessions().Get(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := restored.Send(ctx, "hello", key)
	if err != nil || replay.ID != result.RunID {
		t.Fatal(replay, err)
	}
	history, err := restored.Messages(ctx, app.Page{})
	if err != nil || len(history.Items) != 2 || history.Items[1].Text != result.Text {
		t.Fatal(history, err)
	}
}
