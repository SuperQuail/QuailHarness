package bot

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestInteractivePriority(t *testing.T) {
	cfg, _, _ := fixture(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var calls atomic.Int32
	start := make(chan struct{})
	next := make(chan struct{})
	release := make(chan struct{})
	cfg.Model = decisionModel(func(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
		n := calls.Add(1)
		input := req.Messages[len(req.Messages)-1].Text
		if n == 1 {
			if err := emit(core.Delta{Kind: "reasoning_summary", Text: "first", ReasoningKind: "thinking"}); err != nil {
				return core.Reply{}, err
			}
			close(start)
			select {
			case <-ctx.Done(): // Simulate a stale completion that ignores cancellation.
			case <-release:
			}
			return core.Reply{Text: `{"action":"chat","answer":"original"}`}, nil
		}
		if n != 2 || input != "hello\nnew request" {
			t.Errorf("unexpected input %q, call %d", input, n)
		}
		close(next)
		select {
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		case <-release:
		}
		return core.Reply{Text: `{"action":"chat","answer":"updated"}`, ReasoningSummary: "new", ReasoningKind: "thinking"}, nil
	})
	s := openTest(t, cfg)
	in := Request{Key: "turn", Text: "hello"}
	events := make(chan Preview, 20)
	done := make(chan Reply, 2)
	subscribe := func(in Request) {
		r, err := s.Interact(ctx, in, func(p Preview) error { events <- p; return nil })
		if err != nil {
			t.Error(err)
		}
		done <- r
	}
	go subscribe(in)
	select {
	case <-start:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for {
		select {
		case p := <-events:
			if p.ReasoningSummary == "" {
				continue
			}
			if p.Text != "" || p.ReasoningSummary != "first" {
				t.Fatal(p)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		break
	}
	go subscribe(Request{Key: "turn"})
	edit := Control{Action: "append", RunID: "turn", Key: "edit", Version: 1, Text: "new request"}
	want := "updated"
	for range 2 {
		p, err := s.EditTurn(ctx, edit)
		if err != nil || p.State != "Running" || p.Version != 2 || p.ReasoningSummary != "" {
			t.Fatal(p, err)
		}
	}

	select {
	case <-next:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(release)
	for range 2 {
		select {
		case got := <-done:
			if got.Text != want {
				t.Fatal(got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	h, err := s.History(ctx)
	if err != nil || len(h) != 1 || h[0].Reply.Text != want {
		t.Fatal(h, err)
	}
	if h[0].Request.Input() != "hello\nnew request" || h[0].Reply.ReasoningSummary != "new" {
		t.Fatal(h)
	}
	if got := send(t, s, in); got.Text != want || calls.Load() != 2 {
		t.Fatal(got, calls.Load())
	}
}

func TestAmbiguousTurnOneRequest(t *testing.T) {
	for _, dispatch := range []bool{false, true} {
		cfg, _, _ := fixture(t, nil)
		var calls atomic.Int32
		var shown atomic.Bool
		allow := make(chan struct{})
		cfg.Model = decisionModel(func(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
			calls.Add(1)
			if err := emit(core.Delta{Kind: "reasoning_summary", Text: "preview"}); err != nil {
				return core.Reply{}, err
			}
			if shown.Load() {
				t.Error("preview before classification")
			}
			packet := `{"action":"chat","answer":"ok"}`
			if dispatch {
				packet = `{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"}]}`
			}
			if err := emit(core.Delta{Kind: "text", Text: packet}); err != nil {
				return core.Reply{}, err
			}
			if !dispatch {
				select {
				case <-allow:
				case <-ctx.Done():
					return core.Reply{}, ctx.Err()
				}
			}
			return core.Reply{Text: packet, ReasoningSummary: "preview"}, nil
		})
		s := openTest(t, cfg)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		in := Request{Key: "request", Text: "让前端修按钮"}
		got, err := s.Interact(ctx, in, func(p Preview) error {
			if p.ReasoningSummary != "" {
				if !shown.Swap(true) {
					close(allow)
				}
				if dispatch || strings.Contains(p.Text, "action") {
					t.Error("decision leaked")
				}
			}
			return nil
		})
		cancel()
		if err != nil || shown.Load() == dispatch || calls.Load() != 1 || dispatch != (len(got.Items) == 1) || dispatch && got.ReasoningSummary != "" {
			t.Fatal(got, err, calls.Load())
		}
		if _, err := s.Interact(t.Context(), in, func(Preview) error { return errors.New("replayed preview") }); err != nil || calls.Load() != 1 {
			t.Fatal(err)
		}
	}
}

func TestOrphanedBotTurnDoesNotRestart(t *testing.T) {
	cfg, _, _ := fixture(t, nil)
	var calls atomic.Int32
	started := make(chan struct{})
	cfg.Model = decisionModel(func(ctx context.Context, _ core.Request, _ func(core.Delta) error) (core.Reply, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			return core.Reply{}, ctx.Err()
		}
		return core.Reply{Text: `{"action":"chat","answer":"new reply"}`}, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	disconnected := make(chan error, 1)
	go func() {
		_, err := s.Interact(ctx, Request{Key: "active", Text: "question"}, func(Preview) error { return nil })
		disconnected <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if err = <-disconnected; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	reopened := openTest(t, cfg)
	p, err := reopened.ActiveTurn(ctx)
	if err != nil || p != nil || calls.Load() != 1 {
		t.Fatal(p, err)
	}
	if _, err = reopened.Interact(ctx, Request{Key: "active", Text: "question"}, ignorePreview); !errors.Is(err, context.Canceled) {
		t.Fatal("abandoned request was readmitted", err)
	}
	turns, err := reopened.History(ctx)
	if err != nil || len(turns) != 1 || !turns[0].Stopped || turns[0].Request.Text != "question" || turns[0].Reply.Text != "" {
		t.Fatal("abandoned input lost or dispatched", turns, err)
	}
	answer, err := reopened.Interact(ctx, Request{Key: "another", Text: "follow up"}, ignorePreview)
	if err != nil || answer.Text != "new reply" || calls.Load() != 2 {
		t.Fatal(answer, err)
	}
}
