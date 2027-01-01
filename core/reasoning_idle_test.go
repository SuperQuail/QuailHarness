package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Deliver complete wire frames on the virtual clock. A blocked read observes
// the same cancellation as a net/http response body, including before EOF.
type idleTestBody struct {
	ctx    context.Context
	frames []string
	gap    time.Duration
}

func (b *idleTestBody) Read(p []byte) (int, error) {
	if len(b.frames) == 0 {
		return 0, io.EOF
	}
	select {
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	case <-time.After(b.gap):
		frame := b.frames[0]
		b.frames = b.frames[1:]
		return copy(p, frame), nil
	}
}

func TestReasoningIdleLongStream(t *testing.T) {
	for _, visible := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			m, err := NewModel(ModelConfig{Protocol: "openai-compatible", Endpoint: "https://provider.test/v1", RemoteID: "demo", ReasoningLevels: []string{"ultra"}})
			if err != nil {
				t.Fatal(err)
			}
			// Start with the actual two-minute default. Replace only the wire.
			m.cfg.HTTPClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				frames := make([]string, 20)
				for i := range frames[:19] {
					frames[i] = `data: {"choices":[{"delta":{"reasoning_content":"x"}}]}` + "\n\n"
					if i >= 9 {
						frames[i] = `data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":"x"}]}}]}` + "\n\n"
					}
				}
				frames[19] = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
				body := &idleTestBody{ctx: req.Context(), frames: frames, gap: 30 * time.Second}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
			})
			start := time.Now()
			var preview strings.Builder
			reply, err := m.Stream(t.Context(), Request{Messages: []Message{{Role: "user", Text: "test"}}, ReasoningEffort: "ultra", IncludeReasoningSummary: visible}, func(d Delta) error {
				preview.WriteString(d.Text)
				return nil
			})
			want := ""
			if visible {
				want = strings.Repeat("x", 19)
			}
			if err != nil || reply.Text != "ok" || preview.String() != want+"ok" || reply.ReasoningSummary != want || time.Since(start) != 600*time.Second {
				t.Fatalf("visible=%v elapsed=%v reply=%q preview=%q err=%v", visible, time.Since(start), reply.Text, preview.String(), err)
			}
			if m.cfg.HTTPClient.Timeout != 2*time.Minute {
				t.Fatal("shared client changed")
			}
		})
	}
}

func TestReasoningIdleLastProgress(t *testing.T) {
	for _, tc := range []struct{ protocol, progress, noise string }{
		{"openai", `data: {"choices":[{"delta":{"reasoning":"x"}}]}`, `data: {"choices":[{"delta":{"content":""}}]}`},
		{"openai", `data: {"choices":[{"delta":{"content":"x"}}]}`, `data: {"choices":[],"usage":{"completion_tokens":1}}`},
		{"openai", `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{"}}]}}]}`, `: keep-alive`},
		{"ollama", `{"message":{"thinking":"x"}}`, `{"message":{"content":""}}`},
		{"gemini", `data: {"candidates":[{"content":{"parts":[{"thought":true,"text":"x"}]}}]}`, `: ping`},
		{"anthropic", "data: " + messagesStarted + "\n\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"x"}}`, `data: {"type":"ping"}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, err := NewModel(ModelConfig{Protocol: tc.protocol, RemoteID: "demo", ReasoningSummary: true})
				if err != nil {
					t.Fatal(err)
				}
				var calls int
				m.cfg.HTTPClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					frames := []string{tc.progress + "\n\n", tc.noise + "\n\n", tc.noise + "\n\n", tc.noise + "\n\n"}
					body := &idleTestBody{ctx: req.Context(), frames: frames, gap: 100 * time.Second}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
				})
				start := time.Now()
				reply, err := m.Stream(t.Context(), Request{Messages: []Message{{Role: "user", Text: "test"}}, IncludeReasoningSummary: true}, func(Delta) error { return nil })
				if !errors.Is(err, ErrReasoningIdle) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || time.Since(start) != 340*time.Second {
					t.Fatalf("elapsed=%v err=%v", time.Since(start), err)
				}
				if calls != 1 || len(reply.Calls) != 0 || reply.Text != "" {
					t.Fatalf("requests=%d partial reply=%+v", calls, reply)
				}
			})
		})
	}
}

func TestReasoningIdleScope(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stream       bool
		effort       string
		levels       []string
		hostTimeout  time.Duration
		cancelAfter  time.Duration
		wantDuration time.Duration
		wantError    error
	}{
		{"plain", true, "", nil, 0, 0, 120 * time.Second, context.DeadlineExceeded},
		{"off", true, "none", []string{"none", "high"}, 0, 0, 120 * time.Second, context.DeadlineExceeded},
		{"only_off", true, "", []string{"none"}, 0, 0, 120 * time.Second, context.DeadlineExceeded},
		{"non_stream", false, "high", []string{"high"}, 0, 0, 120 * time.Second, context.DeadlineExceeded},
		{"waiting_for_headers", true, "high", []string{"high"}, 0, 0, 240 * time.Second, ErrReasoningIdle},
		{"caller_timeout", true, "high", []string{"high"}, time.Minute, 0, time.Minute, context.DeadlineExceeded},
		{"stop", true, "high", []string{"high"}, 0, time.Second, time.Second, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := ModelConfig{Protocol: "openai", RemoteID: "demo", ReasoningLevels: tc.levels}
				if tc.hostTimeout > 0 {
					cfg.HTTPClient = &http.Client{Timeout: tc.hostTimeout}
				}
				m, err := NewModel(cfg)
				if err != nil {
					t.Fatal(err)
				}
				m.cfg.HTTPClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
					<-req.Context().Done()
					return nil, req.Context().Err()
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.cancelAfter > 0 {
					time.AfterFunc(tc.cancelAfter, cancel)
				}
				start := time.Now()
				req := Request{Messages: []Message{{Role: "user", Text: "test"}}, ReasoningEffort: tc.effort, IncludeReasoningSummary: true}
				if tc.stream {
					_, err = m.Stream(ctx, req, func(Delta) error { return nil })
				} else {
					_, err = m.Generate(ctx, req)
				}
				if !errors.Is(err, tc.wantError) || errors.Is(err, ErrReasoningIdle) != (tc.wantError == ErrReasoningIdle) || time.Since(start) != tc.wantDuration {
					t.Fatalf("elapsed=%v err=%v", time.Since(start), err)
				}
			})
		})
	}
}
