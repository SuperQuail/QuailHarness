package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestVisibleThinkingStreamsAndRestoresToolState(t *testing.T) {
	for _, tc := range []struct {
		protocol, remote, kind, option, replay string
		events                                 []string
		final                                  string
	}{
		{
			"openai-compatible", "deepseek", "thinking", `"reasoning_effort":"high"`, `"reasoning_content":"first second"`,
			[]string{
				`{"choices":[{"delta":{"reasoning_content":"first","reasoning":"duplicate"}}]}`,
				`{"choices":[{"delta":{"reasoning_content":" second","content":"hello"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"id":"tool","function":{"name":"echo","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
				`[DONE]`,
			}, `{"choices":[{"message":{"content":"ok","reasoning_content":"final"},"finish_reason":"stop"}]}`,
		},
		{
			"ollama", "local", "thinking", `"think":"high"`, `"thinking":"first second"`,
			[]string{
				`{"message":{"role":"assistant","thinking":"first"}}`,
				`{"message":{"role":"assistant","thinking":" second","content":"hello"}}`,
				`{"message":{"role":"assistant","tool_calls":[{"function":{"name":"echo","arguments":{}}}]},"done":true}`,
			}, `{"message":{"role":"assistant","content":"ok","thinking":"final"},"done":true}`,
		},
		{
			"gemini", "native", "", `"includeThoughts":true`, `"thoughtSignature":"opaque"`,
			[]string{
				`{"candidates":[{"content":{"parts":[{"thought":true,"text":"first"}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"thought":true,"text":" second"},{"text":"hello"},{"thoughtSignature":"opaque"}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"echo","args":{}}}]},"finishReason":"STOP"}]}`,
			}, `{"candidates":[{"content":{"parts":[{"thought":true,"text":"final"},{"text":"ok"}]},"finishReason":"STOP"}]}`,
		},
		{
			"anthropic", "claude-sonnet-4-6", "", `"display":"summarized"`, `"signature":"opaque"`,
			[]string{
				messagesStarted,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"first"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":" second"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"opaque"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"cipher"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":"hello"}}`,
				`{"type":"content_block_stop","index":2}`,
				`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"tool","name":"echo","input":{}}}`,
				`{"type":"content_block_stop","index":3}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
				`{"type":"message_stop"}`,
			}, `{"id":"2","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"final"},{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`,
		},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				body := string(b)
				if !strings.Contains(body, tc.option) {
					t.Error(body)
				}
				if calls.Add(1) == 1 {
					if tc.protocol == "ollama" {
						fmt.Fprintln(w, strings.Join(tc.events, "\n"))
					} else {
						writeMessagesEvents(w, tc.events...)
					}
					return
				}
				if !strings.Contains(body, tc.replay) || tc.protocol == "anthropic" && !strings.Contains(body, `"data":"cipher"`) {
					t.Error("missing continuation", body)
				}
				io.WriteString(w, tc.final)
			}))
			defer srv.Close()
			m, err := NewModel(ModelConfig{Protocol: tc.protocol, RemoteID: tc.remote, Endpoint: srv.URL, ReasoningLevels: []string{"high"}})
			if err != nil {
				t.Fatal(err)
			}
			req := exampleModelRequest()
			req.IncludeReasoningSummary, req.ReasoningEffort = true, "high"
			var deltas []Delta
			reply, err := m.Stream(t.Context(), req, func(d Delta) error {
				deltas = append(deltas, d)
				return nil
			})
			if err != nil || len(deltas) < 3 || len(reply.Calls) != 1 || reply.ReasoningSummary != "first second" || reply.ReasoningKind != tc.kind || reply.Text != "hello" {
				t.Fatal(err, reply, deltas)
			}
			for i, want := range []string{"first", " second"} {
				if d := deltas[i]; d.Kind != "reasoning_summary" || d.Text != want || d.ReasoningKind != tc.kind {
					t.Fatal(d)
				}
			}
			next, err := reply.Continue(ToolOutput{CallID: reply.Calls[0].CallID, Data: []byte("true")})
			wire := string(raw([]any{reply, next, deltas}))
			if err != nil || strings.Contains(wire, "opaque") || strings.Contains(wire, "cipher") || strings.Contains(string(raw(next)), "first") {
				t.Fatal(err, wire)
			}
			var saved ProtocolState
			if err := json.Unmarshal(raw(reply.ProtocolState()), &saved); err != nil {
				t.Fatal(err)
			}
			next = next.WithProtocol(&saved)
			tampered := CloneRequest(next)
			tampered.Messages[1].Text = "edited"
			if _, err := m.Generate(t.Context(), tampered); !errors.Is(err, ErrDenied) {
				t.Fatal(err)
			}
			final, err := m.Generate(t.Context(), next)
			if err != nil || final.ReasoningSummary != "final" || final.Text != "ok" || calls.Load() != 2 {
				t.Fatal(err, final)
			}
		})
	}
}

func TestChatReasoningOptional(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeMessagesEvents(w, `{"choices":[{"delta":{"reasoning":{"private":"opaque"}}}]}`,
			`{"choices":[{"delta":{"reasoning":"visible","content":"answer"},"finish_reason":"stop"}]}`, "[DONE]")
	}))
	defer srv.Close()
	m, err := NewModel(ModelConfig{Protocol: "openai-compatible", RemoteID: "gateway", Endpoint: srv.URL, ReasoningLevels: []string{"none"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		enable       bool
		effort, want string
	}{{false, "", ""}, {true, "none", ""}, {true, "", "visible"}} {
		req := exampleModelRequest()
		req.IncludeReasoningSummary, req.ReasoningEffort = tc.enable, tc.effort
		var thinking string
		result, err := m.Stream(t.Context(), req, func(d Delta) error {
			if d.Kind == "reasoning_summary" {
				thinking += d.Text
			}
			return nil
		})
		if err != nil || thinking != tc.want || result.ReasoningSummary != tc.want || result.Text != "answer" || result.ChatReplay() != nil {
			t.Fatal(err, result, thinking)
		}
	}
}

func TestGatewayReasoningDetails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeMessagesEvents(w,
			`{"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.encrypted","text":"private","data":"opaque"},{"type":"reasoning.summary","summary":"part 1"}]}}]}`,
			`{"choices":[{"delta":{"reasoning_content":" part 2","reasoning":" part 2","reasoning_details":[{"type":"reasoning.text","text":" part 2"}],"content":"answer"},"finish_reason":"stop"}]}`,
			"[DONE]")
	}))
	defer srv.Close()
	m, err := NewModel(ModelConfig{Protocol: "openai-compatible", RemoteID: "gateway", Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	req := exampleModelRequest()
	req.IncludeReasoningSummary = true
	var fragments []string
	got, err := m.Stream(t.Context(), req, func(d Delta) error {
		if d.Kind == "reasoning_summary" {
			fragments = append(fragments, d.Text)
		}
		return nil
	})
	if err != nil || got.ReasoningSummary != "part 1 part 2" || got.Text != "answer" || strings.Join(fragments, "") != got.ReasoningSummary || len(fragments) != 2 {
		t.Fatal(got, err, fragments)
	}
}
