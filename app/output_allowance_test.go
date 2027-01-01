package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestAppWindowSizedOutputAllowance(t *testing.T) {
	const window = 1_048_576
	var calls atomic.Int32
	var lastMax atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		var body struct {
			MaxCompletion int    `json:"max_completion_tokens"`
			MaxLegacy     int    `json:"max_tokens"`
			Effort        string `json:"reasoning_effort"`
			Messages      []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		maxOut := body.MaxCompletion
		if maxOut == 0 {
			maxOut = body.MaxLegacy
		}
		lastMax.Store(int64(maxOut))
		if body.Effort != "high" {
			t.Errorf("reasoning_effort = %q, want high", body.Effort)
		}
		inputEstimate := 0
		for _, m := range body.Messages {
			inputEstimate += len(m.Content)/3 + 8
		}
		w.Header().Set("Content-Type", "application/json")
		if maxOut > 0 && inputEstimate+maxOut > window {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"maximum context length exceeded","code":"context_length_exceeded"}}`)
			return
		}
		calls.Add(1)
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	// Build the model through settings-style Provider resolution (NewProviderModel).
	model, err := NewProviderModel(core.ModelConfig{
		Protocol:        "openai-compatible",
		Endpoint:        srv.URL,
		RemoteID:        "auto/group-test",
		ContextWindow:   window,
		MaxOutputTokens: window,
		ReasoningLevels: []string{"high"},
		HTTPClient:      srv.Client(),
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	e := mustOpen(t, Config{Model: model, ContextWindow: window})
	s := mustCreate(t, e, SessionConfig{ReasoningEffort: "high"})
	r, err := s.Chat(t.Context(), "1")
	if err != nil || r.State != "Succeeded" || r.Text != "ok" {
		t.Fatalf("Chat: state=%s text=%q reason=%q err=%v", r.State, r.Text, r.Reason, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1", calls.Load())
	}
	if want := window / 8; lastMax.Load() != int64(want) {
		t.Fatalf("wire max output = %d, want unified reserve %d", lastMax.Load(), want)
	}
}

func TestResponsesWindowSizedOutputAllowance(t *testing.T) {
	const window = 1_048_576
	var gotMax atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		var body struct {
			MaxOutput int `json:"max_output_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		gotMax.Store(int64(body.MaxOutput))
		w.Header().Set("Content-Type", "application/json")
		if body.MaxOutput != window/8 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"maximum context length exceeded","code":"context_length_exceeded"}}`)
			return
		}
		fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer srv.Close()

	m, err := NewProviderModel(core.ModelConfig{
		Protocol:        "openai-compatible",
		Endpoint:        srv.URL + "/v1",
		RemoteID:        "auto/group-test",
		ContextWindow:   window,
		MaxOutputTokens: window,
		HTTPClient:      srv.Client(),
	}, "magpie", "openai-responses")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := core.Generate(t.Context(), m, core.Request{Messages: []core.Message{{Role: "user", Text: "1"}}})
	if err != nil || reply.Text != "ok" {
		t.Fatalf("responses generate: %+v %v", reply, err)
	}
	if gotMax.Load() != int64(window/8) {
		t.Fatalf("wire max_output_tokens = %d, want %d", gotMax.Load(), window/8)
	}
}
