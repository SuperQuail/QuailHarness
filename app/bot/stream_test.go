package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

type decisionModel func(context.Context, core.Request, func(core.Delta) error) (core.Reply, error)

func (m decisionModel) Stream(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
	return m(ctx, req, emit)
}
func (decisionModel) Generate(context.Context, core.Request) (core.Reply, error) {
	panic("unexpected second model request")
}

func TestChatPreviewByteBoundaries(t *testing.T) {
	packet := " \n{" + `"act\u0069on" : "ch\u0061t", "answer" : "你🙂\n\t\r\b\f\"\\\/\u4e16\uD83d\uDE80!"}`
	want := "你🙂\n\t\r\b\f\"\\/世🚀!"
	var p chatPreview
	var last string
	for i := range len(packet) {
		err := p.append(packet[i:i+1], func(text string) error {
			if !utf8.ValidString(text) || !strings.HasPrefix(want, text) || !strings.HasPrefix(text, last) || len(text) == len(last) {
				t.Fatalf("byte %d: %q after %q", i, text, last)
			}
			last = text
			return nil
		})
		if err != nil {
			t.Fatalf("byte %d: %v", i, err)
		}
	}
	if last != want {
		t.Fatalf("got %q, want %q", last, want)
	}
}

func TestInteractiveInvestigationRouting(t *testing.T) {
	cfg, engines, targets := fixture(t, nil)
	targets[2].Name, targets[2].Actions = "RestrictedSSH", []string{"view"}
	cases := map[string]struct {
		workspace, task    string
		dispatch, chatOnly bool
	}{
		"让后端排查为什么超时？": {"api", "排查为什么超时？", true, false},
		"只在前端查一下按钮":   {"web", "查一下按钮", true, false},
		"让前端不要修按钮":    {"web", "修按钮", false, false},
		"前端如何修按钮":     {"web", "修按钮", false, false},
		"让前端修按钮，只查原因": {"web", "修按钮", false, false},
		"检查这个问题":      {chatOnly: true},
		"前端是什么？":      {chatOnly: true},
	}
	cfg.Model = decisionModel(func(_ context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
		input := req.Messages[len(req.Messages)-1].Text
		tc := cases[input]
		prompt := req.Instructions[0].Content
		if strings.Contains(prompt, "Authorized catalog") == tc.chatOnly || strings.Contains(prompt, targets[2].Name) || strings.Contains(prompt, fmt.Sprintf("%q", targets[0].Root)) {
			t.Errorf("%q: unexpected catalog", input)
		}
		packet := `{"action":"chat","answer":"ok"}`
		if !tc.chatOnly {
			packet = fmt.Sprintf(`{"action":"dispatch","jobs":[{"workspace_id":%q,"text":%q}]}`, tc.workspace, tc.task)
		}
		packet = "```json\n" + packet + "\n```"
		if err := emit(core.Delta{Kind: "text", Text: packet}); err != nil {
			return core.Reply{}, err
		}
		return core.Reply{Text: packet}, nil
	})
	s := openTest(t, cfg)
	for input, tc := range cases {
		got, err := s.Interact(t.Context(), Request{Key: input, Text: input}, ignorePreview)
		if err != nil || tc.dispatch && len(got.Items) != 1 || !tc.dispatch && len(got.Items) != 0 {
			t.Fatalf("%q: %+v, %v", input, got, err)
		}
		if tc.dispatch {
			it := got.Items[0]
			if it.WorkspaceID != tc.workspace || it.Title != tc.task || it.RunID == "" {
				t.Fatal("incorrect dispatch", it)
			}
			wait(t, engines[it.WorkspaceID], it)
		}
	}
}

func TestValidateDispatchRestrictions(t *testing.T) {
	targets := []Target{{ID: "web", Name: "前端"}, {ID: "api", Name: "后端"}}
	for _, tc := range []struct {
		input, task string
		allow       bool
	}{
		{"仅在前端查一下按钮", "查一下按钮", true},
		{"针对未登录用户让前端修按钮", "修按钮", true},
		{"无网环境下让前端修按钮", "修按钮", true},
		{"让前端分析为什么超时？", "分析为什么超时？", true},
		{"让前端排查为什么不能登录？", "排查为什么不能登录", true},
		{"让前端检查离线状态不要改代码", "检查离线状态不要改代码", true},
		{"web investigate why this fails?", "investigate why this fails?", true},
		{"让前端不要修按钮", "不要修按钮", false},
		{"禁止前端修按钮", "修按钮", false},
		{"别让前端修按钮", "修按钮", false},
		{"不要在前端修按钮", "修按钮", false},
		{"不许前端修按钮", "修按钮", false},
		{"让前端只修按钮", "修按钮", false},
		{"让前端修按钮。只查原因", "修按钮", false},
		{"前端如何排查超时？", "排查超时？", false},
		{"让后端排查问题。前端如何修按钮？", "修按钮？", false},
		{"让前端排查为什么超时？", "为什么超时？", false},
	} {
		_, jobs, err := validateJobs(tc.input, []job{{"web", tc.task}}, targets)
		if err != nil || (len(jobs) == 1) != tc.allow {
			t.Errorf("%q: jobs=%+v, err=%v", tc.input, jobs, err)
		}
	}
}

func TestFencedDecisionRemainsStrict(t *testing.T) {
	for _, doc := range []string{
		`{"action":"chat","action":"status","answer":"text"}`,
		`{"action":"chat","answer":"text"} {}`,
		`{"action":"chat","answer":"text"} trailing`,
	} {
		if _, ok := decodeDecision(core.Reply{Text: "```json\n" + doc + "\n```"}); ok {
			t.Fatal("accepted malformed fenced decision", doc)
		}
	}
}

func TestStreamDecisionIsolation(t *testing.T) {
	cfg, engines, targets := fixture(t, nil)
	targets[1].Actions = []string{"view"}
	const dispatch = `{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"}]}`
	var packet, final string
	var modelErr error
	var calls int
	cfg.Model = decisionModel(func(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
		calls++
		if strings.Contains(req.Instructions[0].Content, `"后端"`) {
			t.Error("unauthorized target in catalog")
		}
		for _, d := range []core.Delta{{Kind: "tool_args", Text: "private"}, {Kind: "reasoning", Text: "private"}, {Kind: "text", Text: packet}} {
			if err := emit(d); err != nil {
				return core.Reply{}, err
			}
		}
		page, err := engines["web"].Sessions().List(ctx, "pay", app.Page{})
		if err != nil || len(page.Items) != 0 {
			t.Fatal("dispatch before model completion", page, err)
		}
		return core.Reply{Text: final, ReasoningSummary: "dispatch summary"}, modelErr
	})
	s := openTest(t, cfg)
	noPreview := func(text string) error {
		t.Errorf("unexpected preview %q", text)
		return core.ErrInvalid
	}
	for i, doc := range []string{
		`{"answer":"private","action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"}]}`,
		`{"action":"dispatch","answer":"private"}`,
		`{"other":{"action":"chat","answer":"private"}}`,
		`{"action":"chat","action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"}]}`,
		`{"action":"chat","answer":"private","jobs":[{"workspace_id":"web","text":"修按钮"}]}`,
		`{"action":"chat","answer":"private","action":"dispatch"}`,
		`{"action":"chat","answer":"private","answer":"second"}`,
		`{"action":"chat","answer":"private"} {"action":"choose"}`,
		`{"action":"chat","answer":"\q"}`,
		`{"action":"chat","answer":"\uD83D"}`,
		`{"action":"chat","answer":"\uD83D\u0041"}`,
		`{"action":"chat","answer":"\uDE80"}`,
		`{"action":"chat","answer":"` + string([]byte{0xff}) + `"}`,
		`{"action":"dispatch","jobs":[{"workspace_id":"api","workspace_id":"web","text":"修按钮"}]}`,
		`{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮","mode":"full_access"}]}`,
		`{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"},{"text":"private"}]}`,
		`{"action":"cancel","answer":"private"}`, `{"action":"chat"}`, `{"Action":"chat","answer":"private"}`,
		dispatch + " trailing", dispatch[:len(dispatch)-1], "not a decision", "",
	} {
		packet, final = doc, doc
		_, err := s.SendStream(t.Context(), Request{Key: fmt.Sprint(i), Text: "让前端修按钮"}, noPreview)
		if !errors.Is(err, core.ErrInvalid) || calls != i+1 {
			t.Fatalf("document %d: %v, %d calls", i, err, calls)
		}
	}
	in := Request{Key: "work", Text: "让前端修按钮"}
	packet, final, modelErr = dispatch, dispatch, io.ErrUnexpectedEOF
	if _, err := s.SendStream(t.Context(), in, noPreview); !errors.Is(err, modelErr) {
		t.Fatal("lost terminal error", err)
	}
	packet, modelErr = `{"action":"choose"}`, nil
	if _, err := s.SendStream(t.Context(), in, noPreview); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("changed decision", err)
	}
	if h, err := s.load(t.Context()); err != nil || len(h.Turns)+len(h.Entries) != 0 {
		t.Fatal("failed decision persisted", h, err)
	}
	packet = `{"action":"dispatch","jobs":[{"workspace_id":"api","text":"修按钮"}]}`
	final = packet
	r, err := s.SendStream(t.Context(), Request{Key: "denied", Text: "让后端修按钮"}, noPreview)
	if err != nil || len(r.Items) != 0 || strings.Contains(r.Text, "api") {
		t.Fatal(r, err)
	}
	packet, final = dispatch, dispatch
	r, err = s.SendStream(t.Context(), in, noPreview)
	if err != nil || r.ReasoningSummary != "" || len(r.Items) != 1 || r.Items[0].Mode != core.ReadOnly || r.Items[0].RunID == "" {
		t.Fatal(r, err)
	}
	if got := wait(t, engines["web"], r.Items[0]); got.State != "Succeeded" {
		t.Fatal(got)
	}
	before := calls
	if again := send(t, s, in); again.Items[0].RunID != r.Items[0].RunID || calls != before {
		t.Fatal("legacy replay repeated model or dispatch", again)
	}
}

func TestChatSummaryIsOnlyInFinalReceipt(t *testing.T) {
	cfg, _, _ := fixture(t, nil)
	const packet = `{"action":"chat","answer":"ok"}`
	cfg.Model = decisionModel(func(_ context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
		for _, m := range req.Messages {
			if strings.Contains(m.Text, "summary") {
				t.Fatal("summary leaked to later model input")
			}
		}
		for _, d := range []core.Delta{{Kind: "reasoning_summary", Text: "summary"}, {Kind: "text", Text: packet}} {
			if err := emit(d); err != nil {
				return core.Reply{}, err
			}
		}
		return core.Reply{Text: packet, ReasoningSummary: "public summary"}, nil
	})
	s := openTest(t, cfg)
	for _, key := range []string{"a", "b"} {
		r, err := s.SendStream(t.Context(), Request{Key: key, Text: "你好"}, func(text string) error {
			if text != "ok" {
				t.Fatal(text)
			}
			return nil
		})
		if err != nil || r.Text != "ok" || r.ReasoningSummary != "public summary" {
			t.Fatal(r, err)
		}
	}
	history, err := s.History(t.Context())
	if err != nil || len(history) != 2 || history[0].Reply.ReasoningSummary != "public summary" {
		t.Fatal(history, err)
	}
}

func TestStreamConsumerFailureAndCancellation(t *testing.T) {
	cfg, _, _ := fixture(t, nil)
	const packet = `{"action":"chat","answer":"partial"}`
	var calls atomic.Int32
	started := make(chan struct{})
	cfg.Model = decisionModel(func(ctx context.Context, _ core.Request, emit func(core.Delta) error) (core.Reply, error) {
		calls.Add(1)
		if err := emit(core.Delta{Kind: "text", Text: packet}); err == nil {
			close(started)
			<-ctx.Done()
		}
		// Deliberately ignore the consumer failure and return a full packet.
		return core.Reply{Text: packet}, nil
	})
	s := openTest(t, cfg)
	in := Request{Key: "chat", Text: "你好"}
	if _, err := s.SendStream(t.Context(), in, func(string) error { return io.ErrClosedPipe }); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.SendStream(ctx, in, func(string) error { return nil })
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	queued, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if _, err := s.SendStream(queued, Request{Key: "queued", Text: "聊天"}, func(string) error { return nil }); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatal("queued call did not cancel independently", err, ctx.Err())
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || calls.Load() != 2 {
		t.Fatal(err, calls.Load())
	}
	if turns, err := s.History(t.Context()); err != nil || len(turns) != 0 {
		t.Fatal(turns, err)
	}
}
