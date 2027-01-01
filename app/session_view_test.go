package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestSessionHistoryIsolation(t *testing.T) {
	ctx := t.Context()
	var generations atomic.Int32
	cfg := Config{DataDir: t.TempDir(), Root: t.TempDir(), Mode: core.WorkspaceWrite,
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			generations.Add(1)
			return core.Reply{Text: "answer", ReasoningSummary: "saved reasoning"}, nil
		}), Toolset: toolset.Only("read_file", "write_file")}
	e := mustOpen(t, cfg)
	old := map[string]RunResult{}
	for _, id := range []string{"normal", "missing-tool", "collision", "session-format", "run-format", "damaged"} {
		tools := toolset.None()
		if id == "collision" {
			tools = toolset.Only("read_file")
		}
		if id == "missing-tool" {
			tools = toolset.Only("write_file")
		}
		s := mustCreate(t, e, SessionConfig{ID: id, Scope: "scope", Title: "Title " + id, Toolset: tools})
		answer, err := s.Chat(ctx, "question "+id)
		if err != nil || answer.State != "Succeeded" {
			t.Fatal(answer, err)
		}
		old[id] = answer
	}
	// Only touch the test directory. Unsupported runtime formats must not
	// prevent the metadata index or the other sessions from loading.
	err := e.update(ctx, func(tx Transaction) error {
		d, _ := core.BuiltinTool("read_file")
		if err := put(tx, "tools", toolKey(d.Ref), toolRecord{Name: d.Ref.Name, Version: d.Ref.Version, SchemaHash: "different"}); err != nil {
			return err
		}
		db := tx.(sqlTx).tx.Client
		if err := db.Session.UpdateOneID("session-format").SetRuntimeState([]byte(`{"Main":"unfamiliar shape","InternalHistory":true}`)).Exec(ctx); err != nil {
			return err
		}
		return db.Run.UpdateOneID(old["run-format"].RunID).SetRuntimeState([]byte(`{"Cursor":"unfamiliar shape"}`)).Exec(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	damaged := transcriptPath(t, e, "damaged")
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(damaged, []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Toolset = toolset.Only("read_file")
	e = mustOpen(t, cfg)
	list, err := e.Sessions().List(ctx, "scope", Page{})
	if err != nil || len(list.Items) != len(old) {
		t.Fatal(list, err)
	}
	runs, err := e.LatestRuns(ctx)
	if err != nil || len(runs) != len(old) {
		t.Fatal(runs, err)
	}
	for _, info := range list.Items {
		s, err := e.Sessions().Get(ctx, info.ID)
		if err != nil || s.Title != "Title "+info.ID || info.HistoryOnly != s.HistoryOnly {
			t.Fatal(info, err)
		}
		ms, err := s.Messages(ctx, Page{})
		if s.ID == "damaged" {
			if err == nil || len(ms.Items) > 0 {
				t.Fatal("accepted a corrupted transcript")
			}
			continue
		}
		if err != nil || len(ms.Items) != 2 || ms.Items[0].Text != "question "+s.ID || ms.Items[1].Text != "answer" {
			t.Fatal(s.ID, ms, err)
		}
		checkTimelinePages(t, s, 1)
		if s.ID == "normal" {
			if s.HistoryOnly {
				t.Fatal("normal session was blocked")
			}
			continue
		}
		if !s.HistoryOnly {
			t.Fatalf("expected history only: %s", s.ID)
		}
		if s.ID != "run-format" {
			activity, err := s.SessionActivity(ctx, []string{old[s.ID].RunID})
			if err != nil || len(activity) != 1 || activity[0].Summary != "saved reasoning" {
				t.Fatalf("lost reasoning %s: %v %v", s.ID, activity, err)
			}
		}
		if _, err = s.Send(ctx, "must not run"); !errors.Is(err, ErrHistoryOnly) {
			t.Fatal(s.ID, err)
		}
		// A forged handle must not turn off the backend enforcement.
		s.HistoryOnly = false
		if _, err = s.Send(ctx, "must not run"); !errors.Is(err, ErrHistoryOnly) {
			t.Fatal(s.ID, err)
		}
		if _, err = e.Context().Compact(ctx, s.ID, Expect(s.Version)); !errors.Is(err, ErrHistoryOnly) {
			t.Fatal("compact", s.ID, err)
		}
	}
	if int(generations.Load()) != len(old) {
		t.Fatal("history caused a model call")
	}
	normal, err := e.Sessions().Get(ctx, "normal")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := normal.Chat(ctx, "still works"); err != nil || result.Text != "answer" {
		t.Fatal(result, err)
	}
	fresh := mustCreate(t, e, SessionConfig{Scope: "scope"})
	if result, err := fresh.Chat(ctx, "new"); err != nil || result.Text != "answer" {
		t.Fatal(result, err)
	}
	// A damaged run must not poison another session's preview or purge.
	ids := []string{"missing-tool", "session-format", "run-format"}
	preview, err := e.PreviewDelete(ctx, ids)
	if err != nil || len(preview.Items) != 3 || !preview.Items[0].Eligible || !preview.Items[1].Eligible {
		t.Fatal(preview.Items, err)
	}
	if blocked := preview.Items[2]; blocked.Reason != "unverified" || blocked.Eligible || blocked.CanStop || blocked.CanDiscard {
		t.Fatal(blocked)
	}
	result, err := e.ConfirmDeleteStopping(ctx, preview.Token, ids, true)
	if err != nil || len(result.Deleted) != 2 || result.Skipped["run-format"] != "unverified" {
		t.Fatal(result, err)
	}
	if _, err := e.Sessions().Delete(ctx, "run-format", Expect(2)); !errors.Is(err, core.ErrBusy) {
		t.Fatal("unverified run passed direct deletion", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	for _, id := range ids[:2] {
		if _, err := e.Sessions().Get(ctx, id); !errors.Is(err, core.ErrNotFound) {
			t.Fatal(id, err)
		}
	}
	if view, err := e.Sessions().Get(ctx, "run-format"); err != nil || !view.HistoryOnly || int(generations.Load()) != len(old)+2 {
		t.Fatal(view, err)
	}
}

func TestHistoryOnlyDoesNotResumeApproval(t *testing.T) {
	ctx := integrationContext(t)
	runner := &workspaceTestRunner{verdict: "ask"}
	cfg := workspaceTestConfig(runner)
	cfg.DataDir, cfg.Root = t.TempDir(), t.TempDir()
	cfg.Model = core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Calls: []core.ProposedCall{callForTest("one", "exec_command", `{"argv":["test"]}`)}}, nil
	})
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "scope"})
	res, err := s.Chat(ctx, "pending")
	if err != nil || res.ApprovalID == "" {
		t.Fatal(res, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Toolset = toolset.None()
	e = mustOpen(t, cfg)
	view, err := e.Sessions().Get(ctx, s.ID)
	if err != nil || !view.HistoryOnly {
		t.Fatal(view, err)
	}
	run, err := e.Runs().Status(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Append(ctx, run.ID, "edit", Expect(run.Version)); !errors.Is(err, ErrHistoryOnly) {
		t.Fatal(err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: res.ApprovalID, Choice: core.AllowOnce}, Expect(1)); !errors.Is(err, ErrHistoryOnly) {
		t.Fatal(err)
	}
	if len(runner.runs) != 0 {
		t.Fatal("an incompatible command was replayed")
	}
	// The pending receipt remains readable, not silently approved or discarded.
	if _, err = e.Approvals().Get(ctx, res.ApprovalID); err != nil {
		t.Fatal(err)
	}
}

func TestSessionViewBadState(t *testing.T) {
	h := sessionHeader{ID: "legacy", Scope: "p", Title: "legacy title", AccessMode: string(core.ReadOnly), Runtime: json.RawMessage(`{"bad":`)}
	row := h.view()
	if !row.HistoryOnly || row.ID != h.ID || row.Title != h.Title || row.Scope != h.Scope {
		t.Fatal(row)
	}
}

func TestDisplayHistoryVerifiesOldTextWithoutExecutingIt(t *testing.T) {
	ctx := t.Context()
	cfg := Config{DataDir: t.TempDir(), Model: answerModel("old answer")}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "project"})
	if _, err := s.Chat(ctx, "hello"); err != nil {
		t.Fatal(err)
	}
	ms, err := s.Messages(ctx, Page{})
	if err != nil || len(ms.Items) != 2 {
		t.Fatal(err)
	}
	path := transcriptPath(t, e, s.ID)
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a verified record from a different build. Only the parts
	// format changed; the authoritative role, ID, sequence and text remain.
	m := ms.Items[1]
	before := raw(m)
	var old map[string]any
	if err = json.Unmarshal(before, &old); err != nil {
		t.Fatal(err)
	}
	old["Parts"] = "unsupported"
	after := raw(old)
	prefix, tail, ok := bytes.Cut(file, before)
	if !ok {
		t.Fatal("missing answer in fixture")
	}
	file = bytes.Join([][]byte{prefix, after, tail}, nil)
	if err = os.WriteFile(path, file, 0600); err != nil {
		t.Fatal(err)
	}
	err = e.update(ctx, func(tx Transaction) error {
		db := tx.(sqlTx).tx
		id := messageKey(s.ID, m)
		entry, err := db.Client.Message.Get(ctx, id)
		if err != nil {
			return err
		}
		var ref lineRef
		if err = decode(entry.Body, &ref); err != nil {
			return err
		}
		ref.Length += int64(len(after) - len(before))
		ref.Hash = digest(after)
		h, err := get[transcriptHead](tx, "transcripts", s.ID)
		if err != nil {
			return err
		}
		h.End = int64(len(file))
		if err = put(tx, "transcripts", s.ID, h); err != nil {
			return err
		}
		return db.Client.Message.UpdateOneID(id).SetBody([]byte(raw(ref))).Exec(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Messages(ctx, Page{}); err == nil {
		t.Fatal("unexpected executable history")
	}
	if page, err := s.DisplayTimelinePage(ctx, "", 1); err != nil || !page.HistoryOnly || len(page.Messages) != 1 || page.Messages[0].Text != "old answer" || len(page.Messages[0].Parts) != 0 {
		t.Fatal("old format was not safely projected", page, err)
	}
	checkTimelinePages(t, s, 1)
	history, only, err := s.DisplayHistory(ctx)
	if err != nil || !only || len(history) != 2 || history[1].Text != "old answer" || len(history[1].Parts) != 0 {
		t.Fatal(history, only, err)
	}
	if _, err = s.Send(ctx, "blocked"); !errors.Is(err, ErrHistoryOnly) {
		t.Fatal(err)
	}
	if _, err = e.EditMessage(ctx, s.ID, ms.Items[0].ID, "edited", Expect(1)); !errors.Is(err, ErrHistoryOnly) {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, bytes.Replace(file, []byte("old answer"), []byte("bad answer"), 1), 0600); err != nil {
		t.Fatal(err)
	}
	if page, err := s.DisplayTimelinePage(ctx, "", 1); err == nil || len(page.Messages) != 0 {
		t.Fatal("unverified old message returned", page, err)
	}
	if got, _, err := s.DisplayHistory(ctx); err == nil || len(got) != 0 {
		t.Fatal("unverified message returned")
	}
	if _, err := s.Rename(ctx, "保存为历史", Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	if view, err := e.Sessions().Get(ctx, s.ID); err != nil || !view.HistoryOnly {
		t.Fatal("rename changed execution rights", view, err)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(s.Version)); err != nil {
		t.Fatal("deletion required decoding old message content", err)
	}
}
