package core

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestModelHandoffHistory(t *testing.T) {
	prior := History{Messages: []Message{
		{Role: "system", Text: "policy"},
		{Role: "user", Text: "old question"},
		{Role: "assistant", Text: "old answer"},
		{Role: "user", Text: "recent question"},
		{Role: "assistant", Text: "recent answer"},
	}}
	compacted, err := prior.WithSummary("checkpoint", 3, "之前的进度")
	if err != nil {
		t.Fatal(err)
	}
	compacted.Compactions[0].ArchiveRef = "original@v1"
	view, err := compacted.Context()
	if err != nil {
		t.Fatal(err)
	}
	input := Message{Role: "user", Text: "continue"}
	for _, tc := range []struct{ protocol, response string }{
		{"anthropic", `{"id":"1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`},
		{"gemini", `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`},
		{"ollama", `{"message":{"role":"assistant","content":"ok"},"done":true}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			requests := make(chan map[string]any, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				requests <- body
				io.WriteString(w, tc.response)
			}))
			defer srv.Close()
			m, err := NewModel(ModelConfig{Protocol: tc.protocol, RemoteID: "test", Endpoint: srv.URL, HTTPClient: srv.Client()})
			if err != nil {
				t.Fatal(err)
			}
			for _, test := range []struct {
				name    string
				history History
				want    []Message
			}{
				{"plain", prior, prior.Messages[1:]},
				{"compacted", compacted, []Message{{Role: "user", Text: "[Earlier messages omitted.]"}, view[1], prior.Messages[3], prior.Messages[4]}},
			} {
				t.Run(test.name, func(t *testing.T) {
					out, err := RunTurn(t.Context(), m, test.history, input)
					if err != nil || out.Reply.Text != "ok" {
						t.Fatal(err, out.Reply)
					}
					if len(out.History.Messages) != len(prior.Messages)+2 || !reflect.DeepEqual(out.History.Messages[:len(prior.Messages)], prior.Messages) {
						t.Fatal("wire adaptation changed the raw transcript", out.History.Messages)
					}
					checkHandoffWire(t, tc.protocol, <-requests, Assemble(test.want, input))
				})
			}

			for _, invalid := range []Message{
				{Role: "assistant", Text: "ordinary reply"},
				{Role: "assistant", Text: view[1].Text},
				{ID: "real-message", Role: "assistant", Text: view[1].Text, Parts: view[1].Parts},
				{Role: "assistant", Text: view[1].Text, Parts: []Part{{Kind: "text", Text: "unmarked reply"}}},
			} {
				if _, err := RunTurn(t.Context(), m, History{Messages: []Message{invalid}}, input); !errors.Is(err, ErrInvalid) || len(requests) != 0 {
					t.Fatalf("invalid leading assistant reached the wire or returned the wrong error: %+v, %v", invalid, err)
				}
			}
		})
	}
}

func checkHandoffWire(t *testing.T, protocol string, body map[string]any, turns []Message) {
	t.Helper()
	got := body["messages"]
	var want []any
	switch protocol {
	case "anthropic":
		if body["system"] != "policy" {
			t.Error("unexpected system prompt", body)
		}
	case "gemini":
		if string(raw(body["systemInstruction"])) != `{"parts":[{"text":"policy"}]}` {
			t.Error("unexpected system instruction", body)
		}
		got = body["contents"]
	case "ollama":
		want = append(want, map[string]any{"role": "system", "content": "policy"})
	}
	for _, msg := range turns {
		switch protocol {
		case "anthropic":
			want = append(want, map[string]any{"role": msg.Role, "content": []any{map[string]any{"type": "text", "text": msg.Text}}})
		case "gemini":
			if msg.Role == "assistant" {
				msg.Role = "model"
			}
			want = append(want, map[string]any{"role": msg.Role, "parts": []any{map[string]any{"text": msg.Text}}})
		case "ollama":
			want = append(want, map[string]any{"role": msg.Role, "content": msg.Text})
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("wire turns = %v, want %v", got, want)
	}
}
