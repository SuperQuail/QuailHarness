package app

import (
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestTimelineSessionBoundary(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, _ := startAgentRun(t, ctx, e, calls)
	s, err := e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	const key = "internal/813592cf-663c-4258-9992-adb5c4314c04"
	if _, err := e.Runs().Append(ctx, run.ID, "correction", Expect(run.Version), Key(key)); err != nil {
		t.Fatal(err)
	}
	next := calls.next(t, ctx, false)
	if m := next.req.Messages; len(m) != 2 || m[1].Text != "correction" {
		t.Fatal(m)
	}
	trace, err := e.Events().Trace(ctx, run.ID, Page{})
	if err != nil {
		t.Fatal(err)
	}
	var superseded, appended int64
	for _, ev := range trace.Items {
		switch ev.Kind {
		case "model.superseded":
			superseded = ev.Seq
		case "run.append":
			appended = ev.Seq
		}
	}
	if superseded == 0 || appended <= superseded {
		t.Fatal(trace)
	}
	next.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	ms, pos, _, only, err := s.DisplayTimeline(ctx)
	if err != nil || only || len(ms) != 3 || ms[1].Text != "correction" || pos[1].Seq != appended || pos[1].RequestKey != "" {
		t.Fatal(ms, pos, err)
	}
	page, err := s.Messages(ctx, Page{})
	if err != nil || len(page.Items) != 2 || page.Items[0].Text != "parent request" || page.Items[1].Text != "done" {
		t.Fatal(page, err)
	}
	fork, err := s.Fork(ctx, page.Items[1].ForkPoint)
	if err != nil {
		t.Fatal(err)
	}
	ms, pos, _, only, err = fork.DisplayTimeline(ctx)
	if err != nil || only || len(ms) != 2 || len(pos) != 0 {
		t.Fatal(ms, pos, err)
	}
	other := mustCreate(t, e, SessionConfig{Scope: s.Scope})
	if ms, pos, _, _, err := other.DisplayTimeline(ctx); err != nil || len(ms)+len(pos) != 0 {
		t.Fatal(ms, pos, err)
	}
}
