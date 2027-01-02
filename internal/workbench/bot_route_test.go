package workbench

import (
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func TestBotRouteTracksEffectiveEffort(t *testing.T) {
	h := policyHost(t)
	b := &botChat{host: h}
	savePolicy(t, h, func(d *settings.Document) {
		m := &d.Catalog.Providers[0].Models[0]
		m.Reasoning = true
		m.ReasoningLevels = []string{"low", "high"}
		d.Preferences.ReasoningEffort = "low"
	})
	a := b.BotRoute(t.Context()).Value(botRouteKey{}).(botSelection)
	savePolicy(t, h, func(d *settings.Document) { d.Preferences.ReasoningEffort = "high" })
	z := b.BotRoute(t.Context()).Value(botRouteKey{}).(botSelection)
	if a.pin != z.pin || a.effort != "low" || z.effort != "high" {
		t.Fatal(a, z)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[0].Models[0].Name = "renamed" })
	if renamed := b.BotRoute(t.Context()).Value(botRouteKey{}); renamed != z {
		t.Fatal("display name invalidated the generation")
	}
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.DefaultModel = "audit" })
	if other := b.BotRoute(t.Context()).Value(botRouteKey{}); other == z {
		t.Fatal("default model change missed")
	}
}

func TestBotStoppedTurnMatchesOnlyCurrentRoute(t *testing.T) {
	for _, change := range []string{"same", "model", "ssh"} {
		t.Run(change, func(t *testing.T) {
			h := policyHost(t)
			b := &botChat{host: h}
			user := func(text string) core.Message { return core.Message{Role: "user", Text: text} }
			assistant := func(text string) core.Message { return core.Message{Role: "assistant", Text: text} }
			first, answer, stopped, follow := user("original"), assistant("answer"), user("stopped"), user("new")
			prepare := func(want int, messages ...core.Message) {
				t.Helper()
				_, req, err := b.prepare(t.Context(), core.Request{Messages: messages})
				if err != nil || len(req.Messages) != want {
					t.Fatal("wrong historical suffix", req.Messages, err)
				}
				for i, expected := range messages[len(messages)-want:] {
					if req.Messages[i].Role != expected.Role || req.Messages[i].Text != expected.Text {
						t.Fatal("unexpected model history", req.Messages)
					}
				}
			}
			prepare(1, first)
			b.remember([]byte(`{"action":"chat","answer":"answer"}`))
			prepare(3, first, answer, stopped)
			// The provider completed just as the user stopped. Its uncommitted
			// answer must not enter the next request, including on the same route.
			b.remember([]byte(`{"action":"chat","answer":"late proposal"}`))
			want := 1
			switch change {
			case "same":
				want = 4
			case "model":
				savePolicy(t, h, func(d *settings.Document) { d.Catalog.DefaultModel = "audit" })
			case "ssh":
				h.sshRevision.Add(1)
			}
			prepare(want, first, answer, stopped, follow)
			prepare(want+1, first, answer, stopped, follow, user("another"))
		})
	}
}
