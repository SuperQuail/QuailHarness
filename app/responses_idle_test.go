package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/superquail/quailharness/core"
)

type responsesIdleTransport func(*http.Request) (*http.Response, error)

func (f responsesIdleTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestResponsesClientDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Timeout: time.Minute, Transport: responsesIdleTransport(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})}
		m, err := NewProviderModel(core.ModelConfig{
			Protocol: "openai", RemoteID: "demo", Endpoint: "https://api.openai.com/v1",
			ReasoningSummary: true, HTTPClient: client,
		}, "openai", "")
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		req := core.Request{Messages: []core.Message{{Role: "user", Text: "hi"}}}
		_, err = core.Stream(t.Context(), m, req, func(core.Delta) error { return nil })
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, core.ErrReasoningIdle) || time.Since(start) != time.Minute {
			t.Fatalf("elapsed=%v err=%v", time.Since(start), err)
		}
	})
}

func TestResponsesReasoningIdle(t *testing.T) {
	const (
		delta    = `data: {"type":"response.reasoning_summary_text.delta","delta":"r"}`
		private  = `data: {"type":"response.reasoning_text.delta","delta":"private"}`
		complete = `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`
	)
	long := make([]string, 20)
	for i := range long[:19] {
		long[i] = delta
	}
	long[19] = complete
	for _, tc := range []struct {
		name     string
		frames   []string
		cancelAt int
		seconds  int
		wantErr  error
	}{
		{"progress", long, 0, 600, nil},
		{"silence", nil, 0, 240, core.ErrReasoningIdle},
		{"heartbeat", []string{": ping", ": ping", ": ping"}, 0, 240, core.ErrReasoningIdle},
		{"after_delta", []string{delta, ": keepalive", ": keepalive"}, 0, 270, core.ErrReasoningIdle},
		{"private_delta", []string{private, `data: {"type":"response.output_text.delta","delta":""}`}, 0, 270, core.ErrReasoningIdle},
		{"cancel", []string{delta}, 100, 100, context.Canceled},
		{"cancel_before_expiry", nil, 239, 239, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 900*time.Second)
				defer cancel()
				if tc.cancelAt > 0 {
					time.AfterFunc(time.Duration(tc.cancelAt)*time.Second, cancel)
				}
				model, err := NewProviderModel(core.ModelConfig{
					Protocol: "openai", RemoteID: "demo", Endpoint: "https://api.openai.com/v1",
					ReasoningSummary: true, ReasoningLevels: []string{"high"},
				}, "openai", "")
				if err != nil {
					t.Fatal(err)
				}
				// Exercise the provider's default client, substituting only the transport.
				client := model.(*responsesModel).cfg.HTTPClient
				var calls int
				client.Transport = responsesIdleTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					r, w := io.Pipe()
					context.AfterFunc(req.Context(), func() { w.CloseWithError(req.Context().Err()) })
					go func() {
						for _, frame := range tc.frames {
							time.Sleep(30 * time.Second)
							if _, err := io.WriteString(w, frame+"\n\n"); err != nil {
								return
							}
						}
						// Leave the stream open until completion or cancellation.
					}()
					return &http.Response{StatusCode: 200, Body: r}, nil
				})
				start := time.Now()
				req := core.Request{Messages: []core.Message{{Role: "user", Text: "think"}}, IncludeReasoningSummary: true, ReasoningEffort: "high"}
				var preview strings.Builder
				reply, err := core.Stream(ctx, model, req, func(d core.Delta) error { preview.WriteString(d.Text); return nil })
				if calls != 1 || time.Since(start) != time.Duration(tc.seconds)*time.Second || !errors.Is(err, tc.wantErr) {
					t.Fatalf("requests=%d elapsed=%v err=%v", calls, time.Since(start), err)
				}
				if tc.wantErr == core.ErrReasoningIdle && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("missing timeout classification: %v", err)
				}
				if strings.Contains(preview.String(), "private") || client.Timeout != 2*time.Minute {
					t.Fatal("private reasoning exposed or shared timeout modified")
				}
				if err == nil && (reply.Text != "ok" || reply.ReasoningSummary != strings.Repeat("r", 19) || preview.String() != reply.ReasoningSummary) {
					t.Fatalf("incomplete reply: %+v", reply)
				}
			})
		})
	}
}
