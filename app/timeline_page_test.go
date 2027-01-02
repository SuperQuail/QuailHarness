package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Compare the concatenated view with the existing display API, including
// precise placement of failure notices and the host's cross-page reply test.
func checkTimelinePages(t *testing.T, s *Session, sizes ...int) {
	t.Helper()
	ctx := t.Context()
	ms, pos, failures, only, err := s.DisplayTimeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range sizes {
		before := ""
		later := false
		end := len(ms)
		seen := map[string]RunResult{}
		for {
			p, err := s.DisplayTimelinePage(ctx, before, size)
			if err != nil {
				t.Fatalf("limit=%d end=%d: %v", size, end, err)
			}
			start := max(0, end-size)
			if len(p.Messages) != end-start || p.HistoryOnly != only || p.HasLaterReply != later || (p.Previous != "") != (start != 0) {
				t.Fatalf("limit=%d want [%d,%d) later=%v only=%v, got %+v", size, start, end, later, only, p)
			}
			want := map[int]TimelinePosition{}
			for i := start; i < end; i++ {
				if !reflect.DeepEqual(ms[i], p.Messages[i-start]) {
					t.Fatalf("limit=%d row=%d want=%+v got=%+v", size, i, ms[i], p.Messages[i-start])
				}
				if at, ok := pos[i]; ok {
					want[i-start] = at
					later = later || at.ModelResponded
				}
				if id := ms[i].RunID; i+1 == len(ms) || ms[i+1].RunID != id {
					if failure, ok := failures[id]; ok && !reflect.DeepEqual(p.Failures[id], failure) {
						t.Fatalf("misplaced failure for %s at %d: %+v", id, i, p.Failures)
					}
				}
			}
			if !maps.Equal(want, p.Positions) {
				t.Fatalf("wrong positions %d..%d want=%v got=%v", start, end, want, p.Positions)
			}
			for id, f := range p.Failures {
				if _, dup := seen[id]; dup {
					t.Fatalf("duplicate failure for %s", id)
				}
				seen[id] = f
			}
			if start == 0 {
				break
			}
			before, end = p.Previous, start
		}
		if !reflect.DeepEqual(seen, failures) && len(seen)+len(failures) != 0 {
			t.Fatalf("outcomes: %v want %v", seen, failures)
		}
	}
}

func TestTimelinePageBotFirstTurn(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Mode: core.ReadOnly})
	r, err := e.StartBotSession(ctx, botDispatch("first", "inspect", core.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	call := calls.next(t, ctx, false)
	s, err := e.Sessions().Get(ctx, r.SessionID)
	if err != nil || s.AccessMode != core.ReadOnly {
		t.Fatal(s, err)
	}
	if latest, err := e.LatestRunForSession(ctx, s.ID); err != nil || latest.ID != r.ID || latest.State != "Running" {
		t.Fatal(latest, err)
	}
	if _, err := read[transcriptHead](ctx, e, "transcripts", s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("unexpected initial head", err)
	}
	checkTimelinePages(t, s, 1, 100)
	p, err := s.DisplayTimelinePage(ctx, "", 100)
	if err != nil || len(p.Messages) != 1 || p.Messages[0].Text != "inspect" || p.Messages[0].RunID != r.ID || p.HistoryOnly || p.Previous != "" {
		t.Fatal(p, err)
	}
	if _, err := read[transcriptHead](ctx, e, "transcripts", s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("page created a head", err)
	}
	foreign := &Session{e: e, SessionInfo: SessionInfo{ID: s.ID, Scope: "other"}}
	if _, err := foreign.DisplayTimelinePage(ctx, "", 1); !errors.Is(err, core.ErrConflict) {
		t.Fatal("wrong scope accepted", err)
	}
	call.answer <- core.Reply{Text: "done"}
	if done, err := e.Runs().Wait(ctx, r.ID); err != nil || done.State != "Succeeded" {
		t.Fatal(done, err)
	}
	checkTimelinePages(t, s, 1, 100)
}

func TestTimelinePageBotFirstApproval(t *testing.T) {
	ctx := integrationContext(t)
	policy := core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "ask"}, nil
	})
	model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Calls: []core.ProposedCall{callForTest("a", "write_file", `{"path":"draft.txt","content":"draft"}`)}}, nil
	})
	e := mustOpen(t, Config{Root: t.TempDir(), DataDir: t.TempDir(), Mode: core.WorkspaceWrite, Policy: policy, Model: model, Toolset: toolset.Only("write_file")})
	r, err := e.StartBotSession(ctx, botDispatch("first", "write draft", core.WorkspaceWrite))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := e.waitRun(ctx, r.ID, true)
	if err != nil || pending.WaitReason != "approval" || pending.ApprovalID == "" {
		t.Fatal(pending, err)
	}
	s, err := e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	checkTimelinePages(t, s, 1, 100)
	p, err := s.DisplayTimelinePage(ctx, "", 1)
	if err != nil || len(p.Messages) != 1 || p.Messages[0].RunID != r.ID || p.HistoryOnly {
		t.Fatal(p, err)
	}
	if latest, err := e.LatestRunForSession(ctx, s.ID); err != nil || latest.ID != r.ID || latest.ApprovalID != pending.ApprovalID {
		t.Fatal(latest, err)
	}
}

func TestTimelinePageBotFirstFailure(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{}, errors.New("test failure")
	})})
	r, err := e.StartBotSession(ctx, botDispatch("first", "inspect", core.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	if done, err := e.Runs().Wait(ctx, r.ID); err != nil || done.State != "Failed" {
		t.Fatal(done, err)
	}
	s, err := e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	checkTimelinePages(t, s, 1, 100)
	p, err := s.DisplayTimelinePage(ctx, "", 1)
	if err != nil || len(p.Messages) != 1 || p.Messages[0].RunID != r.ID || p.Failures[r.ID].State != "Failed" || p.HistoryOnly {
		t.Fatal(p, err)
	}
}

func TestTimelinePageMissingHead(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: answerModel("answer")})
	for _, committed := range []bool{false, true} {
		s := mustCreate(t, e, SessionConfig{})
		if committed {
			if _, err := s.Chat(ctx, "question"); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.update(ctx, func(tx Transaction) error {
			// Even if the sequence counter is lost, indexed rows are binding.
			if committed {
				row, err := get[sessionRow](tx, "sessions", s.ID)
				if err != nil {
					return err
				}
				row.Seq = 0
				if err := put(tx, "sessions", s.ID, row); err != nil {
					return err
				}
			}
			return tx.Delete("transcripts", s.ID)
		}); err != nil {
			t.Fatal(err)
		}
		p, err := s.DisplayTimelinePage(ctx, "", 50)
		if committed {
			if err == nil || !reflect.DeepEqual(p, TimelinePage{}) {
				t.Fatal("lost indexed transcript treated as empty", p, err)
			}
		} else if err != nil || len(p.Messages)+len(p.Positions)+len(p.Failures) != 0 || p.Previous != "" {
			t.Fatal("empty session", p, err)
		}
	}
}

func TestTimelinePageMixedTurns(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{DataDir: t.TempDir(), ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{Scope: "one"})
	checkTimelinePages(t, s, 1, 100)
	const key = "12345678-abcd-4321-1234-000000000000"
	err := e.update(ctx, func(tx Transaction) error {
		var committed []core.Message
		states := []string{"Failed", "Succeeded", "Cancelled", "Unknown", "Succeeded", "Partial", "Failed", "Running"}
		for i, state := range states {
			id := fmt.Sprintf("turn-%d", i)
			r := runRow{Run: Run{ID: id, SessionID: s.ID, TaskID: "task-" + id, State: state, Cursor: 11, Version: 5}, Started: time.Unix(int64(i+1), 0).UTC(), ModelResponded: i == 4 || i == 7}
			r.Input = core.Message{Role: "user", ID: id + "-input", RunID: id, Text: "question-" + id}
			r.Result.Reason = "provider failure"
			r.Timeline = []timelineAppend{{Seq: 3, Text: "repeat", RequestKey: key}, {Seq: 3, Text: "invalid"}, {Seq: 6, Text: "repeat"}, {Seq: 12, Text: "invalid"}}
			if i == 1 {
				r.Key = "workbench/" + key
			}
			if i == 3 {
				r.Timeline = nil
				r.FailedInputs = []string{"retained-a", "retained-b"}
			}
			if state == "Succeeded" || state == "Partial" {
				out := []core.Message{r.Input, {Role: "tool", ID: id + "-call", RunID: id, Text: "receipt", Parts: []core.Part{{Kind: "tool", CallID: "call"}}}, {Role: "assistant", ID: id + "-reply", RunID: id, Text: "answer"}}
				for j := range out {
					markMessage(&out[j], s.ID, int64(len(committed)+1), 1)
					committed = append(committed, out[j])
				}
			}
			if err := put(tx, "runs", id, r); err != nil {
				return err
			}
		}
		row, err := get[sessionRow](tx, "sessions", s.ID)
		if err != nil {
			return err
		}
		row.Busy, row.Seq = "turn-7", int64(len(committed))
		if err := put(tx, "sessions", s.ID, row); err != nil {
			return err
		}
		return put(tx, "messages", s.ID, committed)
	})
	if err != nil {
		t.Fatal(err)
	}
	checkTimelinePages(t, s, 1, 2, 3, 4, 5, 7, 9, 12, 100)
	p, err := s.DisplayTimelinePage(ctx, "", 1)
	if err != nil || p.Messages[0].Role != "user" || p.Messages[0].ID != "" || p.Positions[0].Seq != 6 || !p.Positions[0].ModelResponded {
		t.Fatal(p, err)
	}
	if err := e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", "turn-7")
		if err != nil {
			return err
		}
		r.Timeline = append(r.Timeline, timelineAppend{Seq: 13, Text: "new"})
		r.Cursor = 13
		return put(tx, "runs", r.ID, r)
	}); err != nil {
		t.Fatal(err)
	}
	older, err := s.DisplayTimelinePage(ctx, p.Previous, 1)
	if err != nil || older.Positions[0].Seq != 3 || older.Positions[0].RequestKey != key {
		t.Fatal(older, err)
	}
}

func TestTimelinePageActiveRunCommitsAcrossPage(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{DataDir: t.TempDir(), ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{Scope: "one"})
	foreign := mustCreate(t, e, SessionConfig{Scope: "other"})
	r := runRow{Run: Run{ID: "active", SessionID: s.ID, TaskID: "root", State: "Running", Cursor: 5, Version: 1}, Started: time.Unix(3, 0).UTC(),
		Input: core.Message{ID: "input", Role: "user", RunID: "active", Text: "original"}, Timeline: []timelineAppend{{Seq: 2, Text: "one"}, {Seq: 3, Text: "two"}}}
	if err := e.update(ctx, func(tx Transaction) error {
		row, err := get[sessionRow](tx, "sessions", s.ID)
		if err != nil {
			return err
		}
		row.Busy = r.ID
		if err := put(tx, "sessions", s.ID, row); err != nil {
			return err
		}
		if err := put(tx, "runs", "prior", runRow{Run: Run{ID: "prior", State: "Failed", SessionID: s.ID}, Started: time.Unix(1, 0).UTC(), Input: core.Message{RunID: "prior", Role: "user", Text: "failed"}}); err != nil {
			return err
		}
		if err := put(tx, "runs", "summary", runRow{Run: Run{ID: "summary", State: "Succeeded", SessionID: s.ID}, Started: time.Unix(2, 0).UTC()}); err != nil {
			return err
		}
		return emit(tx, &r, Event{Kind: "model.reasoning", TaskID: r.TaskID, Data: raw(reasoningEvent{Text: "visible summary"})})
	}); err != nil {
		t.Fatal(err)
	}
	p, err := s.DisplayTimelinePage(ctx, "", 1)
	if err != nil || len(p.Messages) != 1 || p.Messages[0].Text != "two" || p.Positions[0].ModelResponded {
		t.Fatal(p, err)
	}
	latest, err := e.LatestRunForSession(ctx, s.ID)
	if err != nil || latest.ID != r.ID {
		t.Fatal(latest, err)
	}
	for _, view := range []*Session{s, foreign} {
		a, err := view.SessionActivity(ctx, []string{p.Messages[0].RunID, latest.ID})
		if err != nil || view == s && (len(a) != 1 || a[0].Summary != "visible summary") || view == foreign && len(a) > 0 {
			t.Fatal(a, err)
		}
	}
	if err := e.update(ctx, func(tx Transaction) error {
		row, err := get[sessionRow](tx, "sessions", s.ID)
		if err != nil {
			return err
		}
		row.Busy, row.Seq = "", 2
		if err := put(tx, "sessions", s.ID, row); err != nil {
			return err
		}
		ms := core.TurnMessages(r.Input, core.Reply{Text: "final"})
		ms[1].RunID = r.ID
		for i := range ms {
			markMessage(&ms[i], s.ID, int64(i+1), 7)
		}
		r.Transcript, err = tx.(sqlTx).appendTurn(s.ID, ms)
		if err != nil {
			return err
		}
		r.State, r.ModelResponded = "Succeeded", true
		return put(tx, "runs", r.ID, r)
	}); err != nil {
		t.Fatal(err)
	}
	older, err := s.DisplayTimelinePage(ctx, p.Previous, 10)
	if err != nil || !older.HasLaterReply || !slices.Equal(historyMessageTexts(older.Messages), []string{"failed", "original", "one"}) || older.Failures["prior"].State != "Failed" {
		t.Fatal(older, err)
	}
	checkTimelinePages(t, s, 1, 3)
}

func TestTimelinePageLegacyIndexColdRead(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	e := mustOpen(t, Config{DataDir: dir, ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(ctx, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, dir)
	// Recreate the pre-index catalog in this isolated directory only.
	if _, err := db.ExecContext(ctx, "DROP INDEX run_session_id_started_at_id_state"); err != nil {
		t.Fatal(err)
	}
	ver := scalar(t, db, "PRAGMA schema_version")
	dataVer := scalar(t, db, "PRAGMA data_version")
	p, err := ReadSessionIndex(ctx, dir, nil, s.ID, Page{})
	if err != nil || len(p.Items) != 1 || p.Items[0].Run.ID != r.RunID || scalar(t, db, "PRAGMA schema_version") != ver || scalar(t, db, "PRAGMA data_version") != dataVer {
		t.Fatal(p, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, Config{DataDir: dir, ModelID: "mock/demo"})
	if v, err := e.LatestRunForSession(ctx, s.ID); err != nil || v.ID != r.RunID {
		t.Fatal(v, err)
	}
	if n := scalar(t, inspectDB(t, dir), "SELECT count(*) FROM sqlite_schema WHERE type='index' AND name IN ('run_session_id_created_at','run_request_key','run_session_id_started_at_id_state')"); n != 3 {
		t.Fatal(n)
	}
}

func TestTimelinePageAnchorAndReceipt(t *testing.T) {
	ctx := t.Context()
	cfg := Config{DataDir: t.TempDir(), Model: answerModel("answer")}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "project"})
	other := mustCreate(t, e, SessionConfig{Scope: "other"})
	for i := range 3 {
		if _, err := s.Chat(ctx, fmt.Sprint("question-", i), Key(fmt.Sprintf("receipt-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	original, _, _, _, err := s.DisplayTimeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.DisplayTimelinePage(ctx, "", 3)
	if err != nil || p.Previous == "" || !reflect.DeepEqual(p.Messages, original[3:]) {
		t.Fatal(p, err)
	}
	if _, err = s.Chat(ctx, "newer"); err != nil {
		t.Fatal(err)
	}
	older, err := s.DisplayTimelinePage(ctx, p.Previous, 10)
	if err != nil || !reflect.DeepEqual(older.Messages, original[:3]) || older.Previous != "" {
		t.Fatal(older, err)
	}
	conflict := func(s *Session, before string) {
		t.Helper()
		page, err := s.DisplayTimelinePage(ctx, before, 3)
		if !errors.Is(err, core.ErrConflict) || !reflect.DeepEqual(page, TimelinePage{}) {
			t.Fatalf("invalid cursor accepted: %+v, %v", page, err)
		}
	}
	conflict(other, p.Previous)
	conflict(s, p.Previous+"!")
	conflict(s, "42")
	for _, size := range []int{-1, 201} {
		if _, err := s.DisplayTimelinePage(ctx, "", size); !errors.Is(err, core.ErrInvalid) {
			t.Fatal(err)
		}
	}
	if _, err := e.EditMessage(ctx, s.ID, original[0].ID, "edited", Expect(1)); err != nil {
		t.Fatal(err)
	}
	conflict(s, p.Previous)
	checkTimelinePages(t, s, 1, 3, 7)
	r, err := e.Runs().ByKey(ctx, "receipt-0")
	if err != nil || r.ID != original[0].RunID {
		t.Fatal(r, err)
	}
	result, err := e.Runs().Result(ctx, r.ID)
	if err != nil || result.Text != "answer" {
		t.Fatal(result, err)
	}
	stored, err := read[runRow](ctx, e, "runs", r.ID)
	if err != nil || stored.Input.Text != "question-0" {
		t.Fatal("display revision changed stored receipt", stored.Input, err)
	}
	fake := &Session{SessionInfo: SessionInfo{ID: s.ID, Scope: other.Scope}, e: e}
	conflict(fake, "")
	if a, err := other.SessionActivity(ctx, []string{r.ID}); err != nil || len(a) != 0 {
		t.Fatal("other session activity", a, err)
	}
}

func TestTimelinePageForkCompaction(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: answerModel("summary or answer")})
	s := mustCreate(t, e, SessionConfig{Scope: "project"})
	for _, text := range []string{"first", "second", "third"} {
		if _, err := s.Chat(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	point, err := e.Context().Compact(ctx, s.ID, Expect(s.Version))
	if err != nil {
		t.Fatal(err)
	}
	checkTimelinePages(t, s, 1, 3)
	fork, err := s.Fork(ctx, point)
	if err != nil {
		t.Fatal(err)
	}
	checkTimelinePages(t, fork, 1, 2, 5)
	p, err := fork.DisplayTimelinePage(ctx, "", 200)
	if err != nil || len(p.Messages) != 6 || len(p.Positions) != 0 || len(p.Failures) != 0 {
		t.Fatal("fork inherited parent runtime metadata", p, err)
	}
}

func TestTimelinePageMemoryAndExternal(t *testing.T) {
	for _, external := range []bool{false, true} {
		cfg := Config{Model: answerModel("local reply")}
		if external {
			var history []core.Message
			cfg.DataDir = t.TempDir()
			cfg.History = HistoryFuncs{Load: func(context.Context, string) ([]core.Message, error) { return slices.Clone(history), nil }, Save: func(_ context.Context, _ string, msgs []core.Message) error {
				history = append(history, msgs...)
				return nil
			}}
		}
		e := mustOpen(t, cfg)
		s := mustCreate(t, e, SessionConfig{})
		if _, err := s.Chat(t.Context(), "input"); err != nil {
			t.Fatal(err)
		}
		checkTimelinePages(t, s, 1, 5)
	}
}

func TestLatestRunForSession(t *testing.T) {
	ctx := t.Context()
	for _, dir := range []string{"", t.TempDir()} {
		e := mustOpen(t, Config{DataDir: dir, ModelID: "mock/demo"})
		for _, id := range []string{"active", "tie", "nothing", "foreign"} {
			mustCreate(t, e, SessionConfig{ID: id})
		}
		if err := e.update(ctx, func(tx Transaction) error {
			row, err := get[sessionRow](tx, "sessions", "active")
			if err != nil {
				return err
			}
			row.Busy = "busy"
			if err := put(tx, "sessions", row.ID, row); err != nil {
				return err
			}
			for _, v := range []Run{{ID: "busy", SessionID: "active", State: "Running", Version: 3, Cursor: 9, WaitReason: "approval", ApprovalID: "pending"}, {ID: "newer", SessionID: "active", State: "Running"}, {ID: "final", SessionID: "active", State: "Succeeded"}, {ID: "a", SessionID: "tie", State: "Failed"}, {ID: "b", SessionID: "tie", State: "Unknown"}, {ID: "zzz", SessionID: "foreign", State: "Running"}} {
				at := time.Unix(100, 0)
				if v.ID == "busy" {
					at = time.Unix(10, 0)
				}
				if err := put(tx, "runs", v.ID, runRow{Run: v, Started: at}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		all, err := e.LatestRuns(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]string{"active": "busy", "tie": "b", "nothing": ""} {
			v, err := e.LatestRunForSession(ctx, id)
			if err != nil || v != all[id] || v.ID != want {
				t.Fatal(id, v, err)
			}
		}
	}
}

type timelineReadCounter struct {
	io.ReaderAt
	lo, hi, total int64
}

func (r *timelineReadCounter) ReadAt(b []byte, off int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(b, off)
	r.lo = min(r.lo, off)
	r.hi = max(r.hi, off+int64(n))
	r.total += int64(n)
	return n, err
}

func TestTimelinePageReadsBoundedJSONL(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{DataDir: t.TempDir(), ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{Scope: "isolated"})
	const count = 10000
	ms := make([]core.Message, count)
	for i := range ms {
		ms[i] = core.Message{ID: fmt.Sprint("m", i), RunID: fmt.Sprint("run", i/2), Role: []string{"user", "assistant"}[i%2], Text: fmt.Sprintf("body-%05d %s", i, strings.Repeat("q", 200))}
		markMessage(&ms[i], s.ID, int64(i+1), 1)
	}
	var refs []lineRef
	if err := e.update(ctx, func(tx Transaction) error {
		var err error
		refs, err = tx.(sqlTx).appendTurn(s.ID, ms)
		if err != nil {
			return err
		}
		for i := 0; i < len(ms); i += 2 {
			id := ms[i].RunID
			r := runRow{Run: Run{ID: id, SessionID: s.ID, TaskID: "main-" + id, State: "Succeeded", Version: 3, Cursor: 5},
				Input: ms[i], Started: time.Unix(int64(i+10), 0).UTC(), Transcript: refs[i : i+2], ModelResponded: true}
			if err := put(tx, "runs", id, r); err != nil {
				return err
			}
		}
		failed := runRow{Run: Run{ID: "old", SessionID: s.ID, State: "Failed"}, Input: core.Message{Role: "user", RunID: "old", Text: "old failure"}, Started: time.Unix(1, 0).UTC()}
		return put(tx, "runs", failed.ID, failed)
	}); err != nil {
		t.Fatal(err)
	}
	before := ""
	for _, end := range []int{count, count - 100} {
		p, err := s.DisplayTimelinePage(ctx, before, 0)
		if err != nil || !reflect.DeepEqual(p.Messages, ms[end-100:end]) || p.Previous == "" {
			t.Fatalf("end=%d len=%d: %v", end, len(p.Messages), err)
		}
		if err := e.store.View(ctx, func(r Reader) error {
			db := r.(sqlReader)
			head, err := get[transcriptHead](r, "transcripts", s.ID)
			if err != nil {
				return err
			}
			row, err := sessionView(r, s.ID)
			if err != nil {
				return err
			}
			f, err := head.open(db.tx.Root, false)
			if err != nil {
				return err
			}
			defer f.Close()
			counter := &timelineReadCounter{ReaderAt: f, lo: head.End}
			cursor, err := parseTimelineCursor(before)
			if err != nil {
				return err
			}
			var got TimelinePage
			if err := db.timelineWindow(row, head, counter, cursor, 100, &got); err != nil {
				return err
			}
			if err := got.trim(s.ID, head, before, cursor, 100); err != nil {
				return err
			}
			if before == "" {
				id := ms[count-1].RunID
				got.Snapshot = &RunSnapshot{Session: e.sessionInfo(row), Run: Run{ID: id, SessionID: s.ID, TaskID: "main-" + id, State: "Succeeded", Version: 3, Cursor: 5}}
			}
			lo, hi := refs[end-101].Offset, refs[end-1].Offset+refs[end-1].Length
			if !reflect.DeepEqual(got, p) || counter.lo < lo || counter.hi > hi || counter.total > hi-lo || counter.total < hi-refs[end-100].Offset {
				return fmt.Errorf("read outside [%d,%d): %+v", lo, hi, counter)
			}
			// This fixture has 100 visible rows and one look-behind row.
			// Encoded timestamps vary in width, so use this seed's locators.
			var expected int64
			for _, ref := range refs[end-101 : end] {
				expected += ref.Length
			}
			if counter.lo != lo || counter.hi != hi || counter.total != expected {
				return fmt.Errorf("end=%d want %d bytes in [%d,%d), got %d in [%d,%d)", end, expected, lo, hi, counter.total, counter.lo, counter.hi)
			}
			t.Logf("end=%d bytes=%d/%d range=[%d,%d) expected=%d", end, counter.total, head.End, counter.lo, counter.hi, expected)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		before = p.Previous
	}
	// A same-length tamper outside the window is never decoded on the fast
	// path. Reaching it must fail the whole affected page and strict history.
	path := transcriptPath(t, e, s.ID)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.Replace(body, []byte("body-09750"), []byte("fake-09750"), 1)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for range 5 {
		view, err := e.Sessions().Get(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.LatestRunForSession(ctx, s.ID); err != nil {
			t.Fatal(err)
		}
		p, err := view.DisplayTimelinePage(ctx, "", 100)
		if err != nil || len(p.Messages) != 100 {
			t.Fatal(len(p.Messages), err)
		}
		var ids []string
		for _, m := range p.Messages {
			ids = append(ids, m.RunID)
		}
		if _, err := view.SessionActivity(ctx, ids); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("warm Get + latest + 100 + activity average=%v", time.Since(start)/5)
	if p, err := s.DisplayTimelinePage(ctx, before, 100); err == nil || !reflect.DeepEqual(p, TimelinePage{}) {
		t.Fatal("tampered page leaked", len(p.Messages), err)
	}
	if v, err := e.history(ctx, sessionRow{SessionInfo: s.SessionInfo, InternalHistory: true}); err == nil || len(v) > 0 {
		t.Fatal("strict history skipped damage", err)
	}
}
