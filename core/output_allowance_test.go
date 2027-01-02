package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// strictChatServer emulates an OpenAI-compatible endpoint that rejects requests
// whose estimated input plus requested output allowance exceeds the context
// window. It records the wire max_completion_tokens / max_tokens it received.
func strictChatServer(t *testing.T, window int, legacy bool, calls *atomic.Int32, lastMax *atomic.Int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body chatInput
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		maxOut, unexpected := body.MaxTokens, body.LegacyMaxTokens
		if legacy {
			maxOut, unexpected = body.LegacyMaxTokens, body.MaxTokens
		}
		if unexpected != 0 {
			t.Error("output limit sent in the wrong protocol field")
		}
		lastMax.Store(int64(maxOut))
		calls.Add(1)
		// Approximate provider input accounting from the wire messages.
		inputEstimate := 0
		for _, m := range body.Messages {
			if s, ok := m.Content.(string); ok {
				inputEstimate += len(s)/3 + 8
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if maxOut > 0 && inputEstimate+maxOut > window {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":{"message":"This model's maximum context length is %d tokens.","type":"invalid_request_error","code":"context_length_exceeded"}}`, window)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
}

func TestWindowSizedOutputAllowance(t *testing.T) {
	const window = 1_048_576
	for _, tc := range []struct {
		name     string
		window   int
		output   int
		chatMax  bool
		wantMax  int
		wantHard int
	}{
		{"equal_window_chat_max", window, window, true, 131072, 917504},
		{"equal_window_completion_max", window, window, false, 131072, 917504},
		{"output_above_window", 32768, 65536, false, 4096, 28672},
		{"smaller_window_legacy", 32768, 32768, true, 4096, 28672},
		{"unknown_output_keeps_hard", 32768, 0, false, 0, 32768},
		{"ordinary_output_unchanged", 32768, 4096, false, 4096, 32768 - 4096},
		{"large_output_below_window", 32768, 24576, false, 24576, 32768 - 24576},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			var lastMax atomic.Int64
			srv := strictChatServer(t, tc.window, tc.chatMax, &calls, &lastMax)
			defer srv.Close()
			m, err := NewModel(ModelConfig{
				Protocol:        "openai-compatible",
				Endpoint:        srv.URL,
				RemoteID:        "auto/group-test",
				ContextWindow:   tc.window,
				MaxOutputTokens: tc.output,
				ChatMaxTokens:   tc.chatMax,
				ReasoningLevels: []string{"high"},
				HTTPClient:      srv.Client(),
			})
			if err != nil {
				t.Fatal(err)
			}
			budget, err := FitContext(&Request{Messages: []Message{{Role: "user", Text: "1"}}}, m, tc.window, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if budget.Hard != tc.wantHard || m.MaxOutputTokens() != tc.wantMax {
				t.Fatalf("input/output = %d/%d, want %d/%d", budget.Hard, m.MaxOutputTokens(), tc.wantHard, tc.wantMax)
			}
			if tc.wantMax > 0 && ContextReserve(m, tc.window) != tc.wantMax {
				t.Fatalf("reserve = %d, want %d", ContextReserve(m, tc.window), tc.wantMax)
			}
			_, err = RunTurn(t.Context(), m, History{}, Message{Role: "user", Text: "1"})
			if err != nil {
				t.Fatalf("RunTurn failed: calls=%d maxOut=%d err=%v", calls.Load(), lastMax.Load(), err)
			}
			if calls.Load() != 1 {
				t.Fatalf("dispatches = %d, want 1", calls.Load())
			}
			if gotMax := int(lastMax.Load()); gotMax != tc.wantMax {
				t.Fatalf("wire max tokens = %d, want %d", gotMax, tc.wantMax)
			}
			// A smaller host limit cannot change the cap already bound to the client.
			if tc.wantMax > 0 {
				b, err := FitContext(&Request{}, m, tc.wantMax, nil, nil)
				if err != nil || b.Hard != 0 {
					t.Fatalf("host limit equal to the effective output cap: hard=%d err=%v", b.Hard, err)
				}
			}
		})
	}
}

func TestAnthropicWindowSizedOutputAllowance(t *testing.T) {
	const window = 65536
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		if body.MaxTokens != window/8 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"unexpected max_tokens"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}`)
	}))
	defer srv.Close()
	m, err := NewModel(ModelConfig{
		Protocol:        "anthropic",
		Endpoint:        srv.URL + "/v1",
		RemoteID:        "claude-test",
		ContextWindow:   window,
		MaxOutputTokens: window,
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := m.Chat(t.Context(), "1")
	if err != nil || reply.Text != "ok" {
		t.Fatalf("anthropic Chat: %q %v", reply.Text, err)
	}
}
