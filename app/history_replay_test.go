package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func historyMessageTexts(ms []core.Message) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Text
	}
	return out
}

func TestHistoryUnknownTurnReplaysOnContinue(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	dataDir := t.TempDir()
	var toolCalls atomic.Int32
	var continueRequests atomic.Int32
	var continueMessages [][]core.Message
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "tool" {
			return core.Reply{}, errors.New("unexpected tool result replay")
		}
		switch last.Text {
		case "核验先前提示词的修改进度":
			return core.Reply{Text: "检查文件", Calls: []core.ProposedCall{
				callForTest("call-unknown", "exec_command", `{"argv":["go","version"]}`),
			}}, nil
		case "继续":
			continueRequests.Add(1)
			continueMessages = append(continueMessages, core.CloneRequest(req).Messages)
			return core.Reply{Text: "已核对"}, nil
		default:
			return core.Reply{Text: "先前回复"}, nil
		}
	})
	cfg := Config{
		DataDir: dataDir, Root: root, Mode: core.FullAccess,
		Toolset: toolset.Of(toolset.Commands),
		Runner: core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
			toolCalls.Add(1)
			return nil, errors.Join(core.ErrOutcomeUnknown, errors.New("PRIVATE_TRANSPORT_SECRET"))
		}),
		Model: model,
	}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "project"})

	if first, err := s.Chat(ctx, "背景问题"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	unknown, err := s.Chat(ctx, "核验先前提示词的修改进度")
	if err != nil || unknown.State != "Unknown" {
		t.Fatal("expected unknown tool outcome", unknown, err)
	}
	if row, err := read[sessionRow](ctx, e, "sessions", s.ID); err != nil || row.ContextAnchor != nil {
		t.Fatal("context anchor survived unknown turn", row.ContextAnchor, err)
	}

	assertDisplay := func(t *testing.T, s *Session) {
		t.Helper()
		ms, _, failures, only, err := s.DisplayTimeline(ctx)
		want := []string{"背景问题", "先前回复", "核验先前提示词的修改进度"}
		if err != nil || only || len(ms) != len(want) || failures[unknown.RunID].State != "Unknown" {
			t.Fatalf("timeline missing unknown run: %v %v %v", ms, failures, err)
		}
		for i := range want {
			if ms[i].Text != want[i] {
				t.Fatalf("display order: %v want %v", historyMessageTexts(ms), want)
			}
		}
		if ms[2].RunID != unknown.RunID {
			t.Fatalf("unknown run id lost: %+v", ms[2])
		}
		checkTimelinePages(t, s, 1, 2, 3)
		// Workbench loads tool activity by RunID from visible user messages.
		act, err := s.SessionActivity(ctx, []string{ms[2].RunID})
		if err != nil {
			t.Fatal(err)
		}
		hasTool := false
		for _, a := range act {
			if a.Kind == "tool" && a.Name == "exec_command" && a.RunID == unknown.RunID {
				hasTool = true
			}
		}
		if !hasTool {
			t.Fatalf("unknown turn tool activity not replayable: %+v", act)
		}
	}
	assertDisplay(t, s)

	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertDisplay(t, s)

	next, err := s.Chat(ctx, "继续")
	if err != nil || next.State != "Succeeded" || next.Text != "已核对" {
		t.Fatal(next, err)
	}
	if toolCalls.Load() != 1 || continueRequests.Load() != 1 {
		t.Fatalf("tool or model replayed unexpectedly: tools=%d model=%d", toolCalls.Load(), continueRequests.Load())
	}
	sent := continueMessages[0]
	var users []string
	var assistantSeen, markerSeen bool
	for _, m := range sent {
		if m.Role == "tool" {
			t.Fatalf("tool message leaked into model context: %+v", m)
		}
		if m.Role == "user" {
			users = append(users, m.Text)
		}
		if m.Role == "assistant" && m.Text == "先前回复" {
			assistantSeen = true
		}
		if m.Role == "assistant" && m.Text == "[Run outcome unknown. Verify effects before proceeding. Do not repeat actions. exec_command=Unknown.]" {
			markerSeen = true
		}
	}
	if len(users) != 3 || users[0] != "背景问题" || users[1] != "核验先前提示词的修改进度" || users[2] != "继续" ||
		!assistantSeen || !markerSeen || bytes.Contains(raw(sent), []byte("PRIVATE_")) {
		t.Fatalf("unsafe or incomplete model context: %+v", historyMessageTexts(sent))
	}

	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	ms, _, failures, only, err := s.DisplayTimeline(ctx)
	wantFinal := []string{"背景问题", "先前回复", "核验先前提示词的修改进度", "继续", "已核对"}
	if err != nil || only || len(ms) != len(wantFinal) || failures[unknown.RunID].State != "Unknown" {
		t.Fatalf("post-continue timeline: %v %v", ms, err)
	}
	for i, want := range wantFinal {
		if ms[i].Text != want {
			t.Fatalf("post-continue order: got %v want %v", historyMessageTexts(ms), wantFinal)
		}
	}
	if page, err := s.Messages(ctx, Page{}); err != nil || len(page.Items) != 4 {
		t.Fatalf("unknown input entered committed messages: %+v %v", page.Items, err)
	}
}

func TestHistoryStoppedTurnNewRequestAfterRestart(t *testing.T) {
	ctx := integrationContext(t)
	started := make(chan struct{})
	var sent []core.Message
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Text == "请修改配置" {
			return core.Reply{Text: "处理中", Calls: []core.ProposedCall{callForTest("c1", "exec_command", `{"argv":["sleep","10"]}`)}}, nil
		}
		sent = req.Messages
		return core.Reply{Text: "done"}, nil
	})
	cfg := Config{
		DataDir: t.TempDir(), Root: t.TempDir(), Mode: core.FullAccess,
		Toolset: toolset.Of(toolset.Commands),
		Runner: core.RunnerFunc(func(c context.Context, _ core.ToolContext) (json.RawMessage, error) {
			close(started)
			<-c.Done()
			return nil, c.Err()
		}),
		Model: model,
	}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	run, err := s.Send(ctx, "请修改配置")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cur, err := e.Runs().Status(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"取消前追加", "只检查，不写入"} {
		accepted, err := e.Runs().Append(ctx, run.ID, text, Expect(cur.Version))
		if err != nil {
			t.Fatal(err)
		}
		cur.Version = accepted.Version
	}
	if _, err := e.Runs().Cancel(ctx, run.ID, "PRIVATE_CANCEL_REASON", Expect(cur.Version)); err != nil {
		t.Fatal(err)
	}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Cancelled" {
		t.Fatal(res, err)
	}

	assertDisplay := func(t *testing.T, s *Session) {
		t.Helper()
		ms, _, failures, only, err := s.DisplayTimeline(ctx)
		if err != nil || only || !slices.Equal(historyMessageTexts(ms), []string{"请修改配置", "取消前追加", "只检查，不写入"}) {
			t.Fatalf("cancelled display: %v only=%v err=%v", historyMessageTexts(ms), only, err)
		}
		checkTimelinePages(t, s, 1, 2)
		if _, ok := failures[run.ID]; ok {
			t.Fatal("cancelled run rendered as failure outcome", failures)
		}
		if history, _, err := s.DisplayHistory(ctx); err != nil || len(history) != 0 {
			t.Fatal("DisplayHistory contract changed for cancelled", history, err)
		}
	}
	assertDisplay(t, s)

	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertDisplay(t, s)
	out, err := s.Chat(ctx, "继续")
	if err != nil || out.State != "Succeeded" || out.RunID == run.ID {
		t.Fatal(out, err)
	}
	var users []string
	for _, m := range sent {
		switch m.Role {
		case "user":
			users = append(users, m.Text)
		case "assistant":
			if !strings.Contains(m.Text, "User stopped") || !strings.Contains(m.Text, "No grants") {
				t.Fatal("unexpected assistant context", m)
			}
		default:
			t.Fatal("replayed tool context", m)
		}
	}
	if len(sent) != 5 || sent[3].Role != "assistant" || sent[4].RunID != out.RunID ||
		!slices.Equal(users, []string{"请修改配置", "取消前追加", "只检查，不写入", "继续"}) ||
		bytes.Contains(raw(sent), []byte("PRIVATE_")) || bytes.Contains(raw(sent), []byte("sleep")) || bytes.Contains(raw(sent), []byte("处理中")) {
		t.Fatalf("unsafe or incomplete stopped history: %v", historyMessageTexts(sent))
	}
	if page, err := s.Messages(ctx, Page{}); err != nil || len(page.Items) != 2 || page.Items[0].RunID != out.RunID {
		t.Fatal("stopped work became a committed answer", page, err)
	}
}

func TestHistoryUnreadableRunOverlayAndStrictBody(t *testing.T) {
	ctx := integrationContext(t)
	t.Run("overlay row tolerance with model strictness", func(t *testing.T) {
		cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			switch req.Messages[len(req.Messages)-1].Text {
			case "原始问题":
				return core.Reply{}, errors.New("model provider HTTP 429")
			case "后续问题":
				return core.Reply{Text: "后续回答"}, nil
			default:
				return core.Reply{Text: "继续回答"}, nil
			}
		})}
		e := mustOpen(t, cfg)
		s := mustCreate(t, e, SessionConfig{})
		failed, err := s.Chat(ctx, "原始问题")
		if err != nil || failed.State != "Failed" {
			t.Fatal(failed, err)
		}
		next, err := s.Chat(ctx, "后续问题")
		if err != nil || next.State != "Succeeded" {
			t.Fatal(next, err)
		}
		err = e.update(ctx, func(tx Transaction) error {
			c := tx.(sqlTx).tx.Client
			// Anchor a valid append plus an out-of-range append on the failed run.
			r, err := c.Run.Get(ctx, failed.RunID)
			if err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal(r.RuntimeState, &m); err != nil {
				return err
			}
			m["Timeline"] = []any{map[string]any{"Seq": 1, "Text": "有效追加"}, map[string]any{"Seq": 999999, "Text": "越界追加"}}
			body, _ := json.Marshal(m)
			if err := c.Run.UpdateOneID(failed.RunID).SetRuntimeState(body).Exec(ctx); err != nil {
				return err
			}
			// Corrupt the next Succeeded run's RuntimeState shape only; its JSONL
			// committed transcript rows are untouched.
			return c.Run.UpdateOneID(next.RunID).SetRuntimeState([]byte(`{"Cursor":"unfamiliar shape"}`)).Exec(ctx)
		})
		if err != nil {
			t.Fatal(err)
		}
		ms, _, _, only, err := s.DisplayTimeline(ctx)
		want := []string{"原始问题", "有效追加", "后续问题", "后续回答"}
		if err != nil || only || len(ms) != len(want) {
			t.Fatalf("DisplayTimeline failed on one bad overlay row: %v %v", historyMessageTexts(ms), err)
		}
		for i := range want {
			if ms[i].Text != want[i] {
				t.Fatalf("bad anchor order: got %v want %v", historyMessageTexts(ms), want)
			}
		}
		// A corrupt live header withholds control state. The verified
		// transcript still has the same history mode as DisplayTimeline.
		page, err := s.DisplayTimelinePage(ctx, "", 1)
		if err != nil || page.Snapshot != nil || page.HistoryOnly != only || len(page.Messages) != 1 || page.Messages[0].Text != want[3] {
			t.Fatalf("corrupt run: snapshot=%v historyOnly=%v lines=%d err=%v", page.Snapshot != nil, page.HistoryOnly, len(page.Messages), err)
		}
		if _, err := s.RunSnapshot(ctx); err == nil {
			t.Fatal("unreadable run header authorized a snapshot")
		}
		checkTimelinePages(t, s, 1, 2, 3)
		// Model and DisplayConversation keep strict run decoding.
		if _, err := e.modelUncommittedTurns(ctx, s.ID); err == nil {
			t.Fatal("model history silently skipped an undecodable run")
		}
		if _, _, err := s.DisplayHistory(ctx); err == nil {
			t.Fatal("DisplayHistory silently skipped an undecodable run")
		}
	})

	t.Run("formal body tamper still rejected", func(t *testing.T) {
		cfg := Config{DataDir: t.TempDir(), Model: answerModel("原始回答正文")}
		e := mustOpen(t, cfg)
		s := mustCreate(t, e, SessionConfig{})
		if _, err := s.Chat(ctx, "正式问题"); err != nil {
			t.Fatal(err)
		}
		path := transcriptPath(t, e, s.ID)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// Same byte length, invalidating the indexed hash.
		tampered := bytes.Replace(data, []byte("原始回答正文"), []byte("篡改回答正文"), 1)
		if bytes.Equal(tampered, data) {
			t.Fatal("fixture text not found")
		}
		if err := os.WriteFile(path, tampered, 0600); err != nil {
			t.Fatal(err)
		}
		if page, err := s.DisplayTimelinePage(ctx, "", 1); err == nil || len(page.Messages) != 0 || len(page.Positions)+len(page.Failures) != 0 {
			t.Fatal("page accepted unverified body", page, err)
		}
		if ms, _, _, _, err := s.DisplayTimeline(ctx); err == nil || len(ms) != 0 {
			t.Fatalf("DisplayTimeline accepted unverified body: %v %v", ms, err)
		}
		if history, _, err := s.DisplayHistory(ctx); err == nil || len(history) != 0 {
			t.Fatal("DisplayHistory accepted unverified body", history, err)
		}
	})
}

func TestHistoryOnlyToolSwitchKeepsFailedAndUncommitted(t *testing.T) {
	ctx := integrationContext(t)
	cfg := Config{DataDir: t.TempDir(), Toolset: toolset.Only("write_file"), Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if req.Messages[len(req.Messages)-1].Text == "失败待续问题" {
			return core.Reply{}, errors.New("model provider HTTP 429")
		}
		return core.Reply{Text: "完成回答"}, nil
	})}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Toolset: toolset.Only("write_file")})
	if r, err := s.Chat(ctx, "已完成问题"); err != nil || r.State != "Succeeded" {
		t.Fatal(r, err)
	}
	failed, err := s.Chat(ctx, "失败待续问题")
	if err != nil || failed.State != "Failed" {
		t.Fatal(failed, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Toolset = toolset.Only("read_file")
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil || !s.HistoryOnly || e.blockedSessions[s.ID] {
		t.Fatalf("expected tool-switch HistoryOnly, got %+v %v", s, err)
	}
	ms, _, failures, only, err := s.DisplayTimeline(ctx)
	if err != nil || !only || len(ms) != 3 || ms[0].Text != "已完成问题" || ms[1].Text != "完成回答" || ms[2].Text != "失败待续问题" ||
		failures[failed.RunID].State != "Failed" {
		t.Fatalf("HistoryOnly timeline lost uncommitted records: %v %v %v", historyMessageTexts(ms), only, err)
	}
	checkTimelinePages(t, s, 1, 2)
	if _, err := s.Send(ctx, "禁止执行"); !errors.Is(err, ErrHistoryOnly) {
		t.Fatal("HistoryOnly execution allowed", err)
	}
}
