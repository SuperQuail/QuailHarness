package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestWatchRunLiveSSE(t *testing.T) {
	for _, protocol := range []string{"openai", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			ctx := integrationContext(t)
			var requests atomic.Int32
			more, finish := make(chan struct{}), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				var body struct{ Stream bool }
				if json.NewDecoder(r.Body).Decode(&body) != nil || !body.Stream || r.Header.Get("Authorization") != "Bearer test" {
					t.Error("missing stream or auth")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				for i, gate := range []chan struct{}{more, finish} {
					text := []string{"早", "安"}[i]
					if protocol == "openai" {
						fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", text)
					} else {
						fmt.Fprintf(w, "data: {\"type\":\"response.reasoning_text.delta\",\"delta\":\"private\"}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", text)
					}
					w.(http.Flusher).Flush()
					select {
					case <-gate:
					case <-r.Context().Done():
						return
					case <-ctx.Done():
						return
					}
				}
				if protocol == "openai" {
					fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"completion_tokens":2}}`+"\n\ndata: [DONE]\n\n")
				} else {
					fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"早安"}]}],"usage":{"output_tokens":2}}}`+"\n\n")
				}
			}))
			t.Cleanup(srv.Close)
			cfg := core.ModelConfig{Protocol: protocol, RemoteID: "demo", APIKey: "test", Endpoint: srv.URL + "/v1", HTTPClient: srv.Client()}
			var m core.LanguageModel = &responsesModel{cfg: cfg}
			if protocol == "openai" {
				client, err := core.NewModel(cfg)
				if err != nil {
					t.Fatal(err)
				}
				m = client
			}
			e := mustOpen(t, Config{Model: m})
			s := mustCreate(t, e, SessionConfig{})
			r, err := s.Send(ctx, "hello")
			if err != nil {
				t.Fatal(err)
			}
			var cursor int64
			var turn string
			err = e.WatchRun(ctx, r.ID, 0, func(ev Event) error {
				if ev.Persistent {
					cursor = ev.Seq
					if ev.Kind == "model.started" {
						turn = ev.TurnID
					}
					return nil
				}
				if ev.Kind != "model.preview" || turn == "" || ev.TurnID != turn || ev.Seq != cursor || string(ev.Data) != `{"text":"早"}` {
					t.Fatalf("bad first preview %+v %s", ev, ev.Data)
				}
				return io.ErrClosedPipe
			})
			if !errors.Is(err, io.ErrClosedPipe) {
				t.Fatal(err)
			}
			close(more)
			ready, done := make(chan struct{}, 2), make(chan error, 2)
			for range 2 {
				go func() {
					seq := cursor
					finished := false
					err := e.WatchRun(ctx, r.ID, cursor, func(ev Event) error {
						if ev.Persistent {
							seq++
							finished = ev.Kind == "run.finished"
						} else if string(ev.Data) == `{"text":"早安"}` {
							ready <- struct{}{}
						} else if string(ev.Data) != `{"text":"早"}` {
							return fmt.Errorf("unexpected preview %s", ev.Data)
						}
						if ev.Seq != seq {
							return fmt.Errorf("sequence %d want %d", ev.Seq, seq)
						}
						return nil
					})
					if err == nil && !finished {
						err = io.ErrUnexpectedEOF
					}
					done <- err
				}()
			}
			for range 2 {
				select {
				case <-ready:
				case err := <-done:
					t.Fatal(err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			close(finish)
			for range 2 {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			res, err := e.Runs().Wait(ctx, r.ID)
			if err != nil || res.Text != "早安" || requests.Load() != 1 || res.Usage.Calls != 1 || number(res.Usage.OutputTokens) != 2 {
				t.Fatal(res, err, requests.Load())
			}
			if err := e.WatchRun(ctx, r.ID, cursor, func(ev Event) error {
				cursor++
				if !ev.Persistent || ev.Seq != cursor {
					return core.ErrInvalid
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type streamStub func(context.Context, core.Request, func(core.Delta) error) (core.Reply, error)

func (f streamStub) Stream(ctx context.Context, r core.Request, emit func(core.Delta) error) (core.Reply, error) {
	return f(ctx, r, emit)
}
func (f streamStub) Generate(context.Context, core.Request) (core.Reply, error) {
	panic("unexpected fallback")
}

func TestWatchRunToolReceipt(t *testing.T) {
	for _, mode := range []string{"complete", "cancel", "broken"} {
		t.Run(mode, func(t *testing.T) {
			ctx := integrationContext(t)
			var calls, executed, approved atomic.Int32
			reg := core.NewToolRegistry()
			err := reg.Register(core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Read a record", Schema: raw(map[string]string{"type": "object"})}, func(context.Context, json.RawMessage) (json.RawMessage, error) {
				executed.Add(1)
				return raw("record"), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			gate := make(chan struct{})
			model := streamStub(func(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
				if calls.Add(1) > 1 {
					last := req.Messages[len(req.Messages)-1]
					if last.Role != "tool" || last.Text != `"record"` {
						return core.Reply{}, core.ErrInvalid
					}
					return core.Reply{Text: "done"}, nil
				}
				if err := emit(core.Delta{Kind: "tool_args", Text: `{"secret":`}); err != nil {
					return core.Reply{}, err
				}
				select {
				case <-gate:
				case <-ctx.Done():
					return core.Reply{}, ctx.Err()
				}
				reply := core.Reply{Calls: []core.ProposedCall{callForTest("c", "lookup", "{}")}}
				if mode == "broken" {
					reply.Text = "partial"
					return reply, fmt.Errorf("%w: malformed model response", core.ErrInvalid)
				}
				return reply, nil
			})
			e := mustOpen(t, Config{Model: model, Tools: reg, Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
				approved.Add(1)
				return core.Decision{Verdict: "allow"}, nil
			})})
			s := mustCreate(t, e, SessionConfig{})
			r, err := s.Send(ctx, "test")
			if err != nil {
				t.Fatal(err)
			}
			var receipts, progress int
			err = e.WatchRun(ctx, r.ID, 0, func(ev Event) error {
				if ev.Kind == "tool.finished" {
					receipts++
				}
				if ev.Kind == "model.tool" {
					progress++
					if ev.Persistent || executed.Load() != 0 || approved.Load() != 0 || strings.Contains(string(ev.Data), "secret") {
						return core.ErrInvalid
					}
					if mode == "cancel" {
						_, err := e.Runs().Cancel(ctx, r.ID, "stop", Expect(r.Version))
						return err
					}
					close(gate)
				}
				return nil
			})
			if err != nil || progress != 1 {
				t.Fatal(err, progress)
			}
			res, err := e.Runs().Wait(ctx, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "complete" {
				if receipts != 1 || executed.Load() != 1 || approved.Load() == 0 || calls.Load() != 2 || res.Text != "done" {
					t.Fatal(res, receipts, executed.Load(), approved.Load(), calls.Load())
				}
			} else {
				if receipts != 0 || executed.Load() != 0 || calls.Load() != 1 || res.Usage.Calls != 1 || res.State != map[string]string{"cancel": "Cancelled", "broken": "Failed"}[mode] {
					t.Fatal(res, receipts, calls.Load())
				}
				msgs, err := s.Messages(ctx, Page{})
				if err != nil {
					t.Fatal(err)
				}
				for _, msg := range msgs.Items {
					if msg.Role == "assistant" {
						t.Fatal(msg)
					}
				}
			}
		})
	}
}

func TestWatchRunFallback(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"choices":[{"message":{"content":"whole"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	m, err := core.NewModel(core.ModelConfig{Protocol: "openai", RemoteID: "demo", Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for _, client := range []core.LanguageModel{m, core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		calls.Add(1)
		return core.Reply{Text: "whole"}, nil
	})} {
		e := mustOpen(t, Config{Model: client})
		s := mustCreate(t, e, SessionConfig{})
		res, err := s.Chat(ctx, "test")
		if err != nil || res.Text != "whole" {
			t.Fatal(res, err)
		}
		if err := e.WatchRun(ctx, res.RunID, 0, func(ev Event) error {
			if !ev.Persistent {
				return core.ErrInvalid
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}

// Hold a live subscriber inside emit until the entire model call and run have
// finished. A timer or a second poll of the active turns cannot recover this.
func TestWatchRunShortTurn(t *testing.T) {
	for _, tc := range []struct {
		name, blockAt, want string
		gateBefore          int
		broken              bool
	}{
		{"catchup", "model.started", `{"text":"早安"}`, 0, false},
		{"last", "model.preview", `{"text":"早"},{"text":"早安"}`, 1, false},
		{"broken", "model.started", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := integrationContext(t)
			gate := make(chan struct{})
			model := streamStub(func(ctx context.Context, _ core.Request, emit func(core.Delta) error) (core.Reply, error) {
				for i, text := range []string{"早", "安"} {
					if i == tc.gateBefore {
						select {
						case <-gate:
						case <-ctx.Done():
							return core.Reply{}, ctx.Err()
						}
					}
					if err := emit(core.Delta{Kind: "text", Text: text}); err != nil {
						return core.Reply{}, err
					}
				}
				if tc.broken {
					return core.Reply{Text: "早安"}, fmt.Errorf("%w: malformed model response", core.ErrInvalid)
				}
				return core.Reply{Text: "早安"}, nil
			})
			e := mustOpen(t, Config{Model: model})
			s := mustCreate(t, e, SessionConfig{})
			r, err := s.Send(ctx, "hello")
			if err != nil {
				t.Fatal(err)
			}
			var cursor int64
			var turn string
			var previews []string
			completed := false
			err = e.WatchRun(ctx, r.ID, 0, func(ev Event) error {
				if ev.Persistent {
					cursor++
				}
				if ev.Seq != cursor {
					return fmt.Errorf("sequence %d want %d", ev.Seq, cursor)
				}
				switch ev.Kind {
				case "model.started":
					turn = ev.TurnID
				case "model.preview":
					if ev.Persistent || completed || turn == "" || ev.TurnID != turn {
						return fmt.Errorf("out-of-order preview %+v", ev)
					}
					previews = append(previews, string(ev.Data))
				case "model.completed":
					completed = true
				}
				if ev.Kind == tc.blockAt && len(previews) == tc.gateBefore {
					close(gate)
					result, err := e.Runs().Wait(ctx, r.ID)
					if err == nil && tc.broken && result.State != "Failed" {
						return fmt.Errorf("unexpected result %+v", result)
					}
					return err
				}
				return nil
			})
			if err != nil || !completed || strings.Join(previews, ",") != tc.want {
				t.Fatal(previews, completed, err)
			}
			if err := e.WatchRun(ctx, r.ID, 0, func(ev Event) error {
				if !ev.Persistent {
					return fmt.Errorf("late preview %+v", ev)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			messages, err := s.Messages(ctx, Page{})
			if err != nil {
				t.Fatal(err)
			}
			if tc.broken {
				for _, msg := range messages.Items {
					if msg.Role == "assistant" {
						t.Fatal("partial assistant in history", msg)
					}
				}
			} else if len(messages.Items) != 2 || messages.Items[1].Text != "早安" {
				t.Fatal(messages)
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			if len(e.previews) != 0 {
				t.Fatal("leaked subscription")
			}
		})
	}
}
