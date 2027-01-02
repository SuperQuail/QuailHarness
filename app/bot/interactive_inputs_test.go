package bot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestInteractiveInputsReload(t *testing.T) {
	cfg, _, _ := fixture(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	parts := []string{"hello\nworld", "补充\n第二行\n", "  again\r\nplease", "  again\r\nplease"}
	starts := make(chan string, len(parts))
	release := make(chan struct{})
	cfg.Model = decisionModel(func(ctx context.Context, req core.Request, _ func(core.Delta) error) (core.Reply, error) {
		starts <- req.Messages[len(req.Messages)-1].Text
		select {
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		case <-release:
			return core.Reply{Text: `{"action":"chat","answer":"ok"}`}, nil
		}
	})
	s := openTest(t, cfg)
	done := make(chan error, 1)
	go func() {
		_, err := s.Interact(ctx, Request{Key: "turn", Text: parts[0]}, func(Preview) error { return nil })
		done <- err
	}()
	for i, text := range parts {
		if i > 0 {
			edit := Control{Key: []string{"", "z", "a", "m"}[i], RunID: "turn", Version: int64(i), Action: "append", Text: text}
			for range 2 {
				p, err := s.EditTurn(ctx, edit)
				if err != nil || !slices.Equal(p.Inputs, parts[:i+1]) {
					t.Fatal(p, err)
				}
			}
		}
		want := strings.Join(parts[:i+1], "\n")
		select {
		case got := <-starts:
			if got != want {
				t.Fatalf("model input %q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		p, err := s.ActiveTurn(ctx)
		if err != nil || p == nil || p.Input != want || !slices.Equal(p.Inputs, parts[:i+1]) {
			t.Fatal(p, err)
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	h, err := openTest(t, cfg).History(ctx)
	if err != nil || len(h) != 1 || !slices.Equal(h[0].Inputs(), parts) || h[0].Request.Input() != strings.Join(parts, "\n") {
		t.Fatal(h, err)
	}
}

type routedBotModel struct {
	decisionModel
	selections atomic.Int32
}

type botRouteToken struct{}

func (m *routedBotModel) BotRoute(ctx context.Context) context.Context {
	return context.WithValue(ctx, botRouteToken{}, m.selections.Add(1))
}

func TestStoppedBotInputIsHistoryOnly(t *testing.T) {
	cfg, _, _ := fixture(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	model := &routedBotModel{}
	cfg.Model = model
	started, second := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	in := Request{Key: "turn", Text: "让前端修按钮"}
	follow := Request{Key: "follow", Text: "继续刚才的话题"}
	var calls atomic.Int32
	model.decisionModel = func(ctx context.Context, req core.Request, _ func(core.Delta) error) (core.Reply, error) {
		switch calls.Add(1) {
		case 1:
			if ctx.Value(botRouteToken{}) != int32(1) || len(req.Messages) != 1 || req.Messages[0].Text != in.Text {
				t.Errorf("wrong first request or route: %v", req.Messages)
			}
			close(started)
			<-ctx.Done()
			// Even if the cancelled model returns a job, it must never run.
			return core.Reply{Text: `{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"}]}`}, nil
		case 2:
			if ctx.Value(botRouteToken{}) != int32(2) || len(req.Messages) != 2 || req.Messages[0].Role != "user" || req.Messages[0].Text != in.Text || req.Messages[1].Text != follow.Text {
				t.Errorf("stopped turn lost or replayed: %v", req.Messages)
			}
			close(second)
			select {
			case <-release:
				return core.Reply{Text: `{"action":"chat","answer":"new"}`}, nil
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			}
		case 3:
			// A provider may copy a job out of history. It cannot use an old
			// target or instruction as authority for a fresh operation.
			return core.Reply{Text: `{"action":"dispatch","jobs":[{"workspace_id":"web","text":"修按钮"}]}`}, nil
		default:
			t.Error("unexpected extra generation")
			return core.Reply{}, core.ErrInvalid
		}
	}
	s := openTest(t, cfg)
	start := func(req Request, entered chan struct{}) <-chan error {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			_, err := s.Interact(ctx, req, ignorePreview)
			done <- err
		}()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-entered:
		}
		return done
	}
	done := start(in, started)
	stop := Control{Key: "stop", Action: "cancel", RunID: in.Key, Version: 1}
	if p, err := s.EditTurn(ctx, stop); err != nil || p.State != "Cancelled" {
		t.Fatal(p, err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	done = start(follow, second)
	if old, err := s.EditTurn(ctx, stop); err != nil || old.State != "Cancelled" || old.RunID != in.Key {
		t.Fatal("old receipt lost", old, err)
	}
	if p, err := s.ActiveTurn(ctx); err != nil || p == nil || p.RunID != follow.Key || p.State != "Running" || p.Version != 1 {
		t.Fatal("old stop affected the new turn", p, err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	replay := send(t, s, follow)
	h, err := s.load(ctx)
	if err != nil || len(h.Turns) != 2 || !h.Turns[0].Stopped || len(h.Entries) != 0 || replay.Text != "new" || calls.Load() != 2 {
		t.Fatal("wrong history or dispatch", h, err, replay)
	}
	blocked, err := s.Interact(ctx, Request{Key: "independent", Text: "让后端查日志"}, ignorePreview)
	if err != nil || len(blocked.Items) != 0 || len(blocked.Choices) == 0 || calls.Load() != 3 {
		t.Fatal("a stopped job authorized a different request", blocked, err)
	}
	if items, err := s.List(ctx); err != nil || len(items) != 0 {
		t.Fatal("unexpected dispatch", items, err)
	}
}
