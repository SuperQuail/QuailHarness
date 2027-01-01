package workbench

import (
	"context"
	"reflect"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// Split every append, input and answer. Compare persisted identities and
// request evidence with a single read, both live and after reopening the DB.
func checkReplayPages(t *testing.T, ctx context.Context, e *app.Engine, id string, want, activities []object) {
	t.Helper()
	s, err := e.Sessions().Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var all []object
	seen := map[string]bool{}
	type identity struct{ run, kind, id any }
	key := func(a object) identity {
		v := a["id"]
		if n, _ := a["seq"].(int64); n > 0 {
			v = n
		}
		return identity{a["runID"], a["kind"], v}
	}
	merged := map[identity]bool{}
	q := request{SessionID: id, Limit: 1}
	for count := 0; ; count++ {
		if count > len(want)+2 {
			t.Fatal("cursor did not progress")
		}
		page, err := displaySession(ctx, e, s, q, nil)
		if err != nil || page["loadFailed"] == true || page["latest"] != (count == 0) {
			t.Fatal(count, page, err)
		}
		if count != 0 && (page["approvalID"] != nil || page["sessionVersion"] != nil || page["runID"] != "" || page["failureReason"] != nil || page["session"].(object)["verified"] != false) {
			t.Fatal("historical controls or failure fallback", page)
		}
		lines := page["messages"].([]object)
		runs := map[any]bool{}
		for _, line := range lines {
			lid, _ := line["lineID"].(string)
			if lid == "" || seen[lid] || lid == line["requestKey"] {
				t.Fatal("missing or duplicated line identity", line)
			}
			seen[lid] = true
			runs[line["runID"]] = true
		}
		pageKeys := map[identity]bool{}
		for _, a := range page["activity"].([]object) {
			if pageKeys[key(a)] || !runs[a["runID"]] && !(count == 0 && a["runID"] == page["runID"]) {
				t.Fatal("duplicate or unrelated activity", count, a)
			}
			pageKeys[key(a)], merged[key(a)] = true, true
		}
		// A reply or an append alone must still project its run's receipts.
		for _, a := range activities {
			if runs[a["runID"]] && !pageKeys[key(a)] {
				t.Fatal("missing window activity", count, a)
			}
		}
		all = append(lines, all...)
		q.Before, _ = page["previous"].(string)
		if q.Before == "" {
			break
		}
	}
	if !reflect.DeepEqual(all, want) || len(merged) != len(activities) {
		t.Fatalf("paged lines or activities differ: %v vs %v, activities %d vs %d", all, want, len(merged), len(activities))
	}
	for _, a := range activities {
		if !merged[key(a)] {
			t.Fatal("lost activity", a)
		}
	}
}

func TestActivityRunIDs(t *testing.T) {
	ms := []core.Message{{Role: "tool", RunID: "one"}, {Role: "system", RunID: "two"}, {Role: "user", RunID: "one"}, {Role: "assistant", RunID: "three"}, {Role: "assistant"}}
	for _, active := range []string{"", "one", "extra"} {
		want := []string{"one", "two", "three"}
		if active == "extra" {
			want = append(want, active)
		}
		if got := activityRunIDs(ms, active); !reflect.DeepEqual(got, want) {
			t.Fatal(got, want)
		}
	}
}

func TestMessagesAnchorAndFork(t *testing.T) {
	h, c := probeHost(t, false)
	h.fallbackID, h.fallback = "fixture", core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: "answer", ReasoningSummary: "summary"}, nil
	})
	ctx := t.Context()
	w := c.ok(object{"op": "open", "root": t.TempDir()})["workspaceID"].(string)
	e, err := h.engine(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"a", "b", "c"} {
		if res, err := s.Chat(ctx, text); err != nil || res.State != "Succeeded" {
			t.Fatal(res.State, err)
		}
	}
	body := object{"op": "messages", "workspaceID": w, "sessionID": s.ID, "limit": 1}
	latest := c.ok(body)
	if latest["latest"] != true || latest["previous"] == nil || len(latest["messages"].([]any)) != 1 || len(latest["activity"].([]any)) != 1 {
		t.Fatal(latest)
	}
	body["before"] = latest["previous"]
	if p := c.ok(body); p["latest"] != false || p["approvalID"] != nil || p["sessionVersion"] != nil || p["runID"] != "" {
		t.Fatal(p)
	}
	prior := c.ok(body)
	if res, err := s.Chat(ctx, "d"); err != nil || res.State != "Succeeded" {
		t.Fatal(res.State, err)
	}
	if again := c.ok(body); !reflect.DeepEqual(prior["messages"], again["messages"]) || !reflect.DeepEqual(prior["activity"], again["activity"]) {
		t.Fatal("append shifted a previous cursor", again)
	}
	other, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := other.Chat(ctx, "foreign")
	if err != nil || foreign.State != "Succeeded" {
		t.Fatal(err)
	}
	mine := latest["runID"].(string)
	got, err := transcriptActivity(ctx, s, []core.Message{{Role: "tool", RunID: foreign.RunID}, {Role: "assistant", RunID: mine}}, foreign.RunID)
	if err != nil || len(got) != 1 || got[0]["runID"] != mine {
		t.Fatal("foreign activity or missing reply", got, err)
	}
	body["before"] = "invalid"
	c.fail(body, 409, "")
	delete(body, "before")
	body["limit"] = 201
	c.fail(body, 400, "")
	point, err := e.Context().Compact(ctx, s.ID, app.Expect(s.Version))
	if err != nil {
		t.Fatal(err)
	}
	fork, err := s.Fork(ctx, point)
	if err != nil {
		t.Fatal(err)
	}
	body["sessionID"], body["limit"], body["before"] = fork.ID, 1, latest["previous"]
	c.fail(body, 409, "")
	for _, sid := range []string{s.ID, fork.ID} {
		v, err := messages(ctx, e, sid)
		if err != nil || len(v["messages"].([]object)) != 8 {
			t.Fatal(v, err)
		}
		if sid == fork.ID && len(v["activity"].([]object)) != 0 {
			t.Fatal("fork inherited parent activity")
		}
		checkReplayPages(t, ctx, e, sid, v["messages"].([]object), v["activity"].([]object))
	}
}
