package core

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOllamaReasoningControlAndPrivateOutput(t *testing.T) {
	received := make(chan any, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		received <- body["think"]
		w.Write([]byte(`{"message":{"role":"assistant","content":"reply","thinking":"private"},"done":true,"done_reason":"stop"}`))
	}))
	defer srv.Close()
	levels := []string{"none", "low", "xhigh"}
	m, err := NewModel(ModelConfig{Protocol: "ollama", Endpoint: srv.URL, RemoteID: "demo", ReasoningLevels: levels})
	if err != nil {
		t.Fatal(err)
	}
	levels[1] = "high"
	for _, tc := range []struct {
		level string
		want  any
	}{{"", nil}, {"none", false}, {"low", "low"}} {
		reply, err := m.Generate(t.Context(), Request{ReasoningEffort: tc.level, Messages: []Message{{Role: "user", Text: "hello"}}})
		if err != nil || reply.Text != "reply" || reply.ReasoningSummary != "" {
			t.Fatal(reply, err)
		}
		if got := <-received; got != tc.want {
			t.Fatal(tc, got)
		}
	}
	for _, level := range []string{"xhigh", "high"} {
		_, err := m.Generate(t.Context(), Request{ReasoningEffort: level, Messages: []Message{{Role: "user", Text: "hello"}}})
		if !errors.Is(err, ErrUnsupported) || len(received) != 0 {
			t.Fatal(level, err)
		}
	}
}
