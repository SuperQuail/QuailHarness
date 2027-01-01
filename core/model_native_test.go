package core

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
)

func TestGeminiNativeStreamAndSignedTools(t *testing.T) {
	ctx := t.Context()
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Header.Get("x-goog-api-key") != "local" || r.Header.Get("Authorization") != "" || r.Method != "POST" || r.URL.Query().Get("key") != "" {
			t.Error("unexpected authentication")
		}
		buf, _ := io.ReadAll(r.Body)
		body := string(buf)
		if !strings.Contains(body, `"systemInstruction"`) || !strings.Contains(body, `"maxOutputTokens":64`) || !strings.Contains(body, `"inlineData"`) || !strings.Contains(body, `"functionDeclarations"`) {
			t.Error(body)
		}
		switch r.URL.Path {
		case "/v1beta/models/test:streamGenerateContent":
			if r.URL.Query().Get("alt") != "sse" {
				t.Error(r.URL)
			}
			writeMessagesEvents(w,
				`{"responseId":"msg","modelVersion":"served","candidates":[{"content":{"role":"model","parts":[{"text":"private","thought":true},{"text":"checking"}]}}]}`,
				`{"responseId":"msg","candidates":[{"content":{"parts":[{"functionCall":{"name":"echo","args":{"n":1}},"thoughtSignature":"opaque"},{"functionCall":{"name":"echo","id":"external","args":{"n":2}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":3,"candidatesTokenCount":4,"thoughtsTokenCount":2}}`)
		case "/v1beta/models/test:generateContent":
			if strings.Contains(body, "private") || strings.Contains(body, localCallPrefix) || strings.Count(body, "opaque") != 1 || strings.Count(body, "functionResponse") != 2 || strings.Count(body, "external") != 2 || !strings.Contains(body, `"error":false`) {
				t.Error(body)
			}
			io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP"}]}`)
		default:
			t.Error(r.URL)
		}
	}))
	defer srv.Close()
	cfg := ModelConfig{Protocol: "gemini", Endpoint: srv.URL, RemoteID: "models/test", Vision: true, APIKey: "local", MaxOutputTokens: 64}
	m, err := NewModel(cfg)
	if err != nil {
		t.Fatal(err)
	}
	req := exampleModelRequest()
	req.Messages[0].Parts = []Part{{Kind: "image", Ref: "data:image/png;base64,YQ=="}}
	var deltas []Delta
	rep, err := m.Stream(ctx, req, func(d Delta) error { deltas = append(deltas, d); return nil })
	if err != nil || len(deltas) != 3 || rep.Text != "checking" || len(rep.Calls) != 2 || rep.RemoteRequestID != "msg" || rep.ModelID != "served" || number(rep.Usage.InputTokens) != 7 || number(rep.Usage.OutputTokens) != 6 || number(rep.Usage.CacheReadTokens) != 3 || strings.Contains(string(raw(rep)), "opaque") {
		t.Fatal(rep, err)
	}
	follow, err := rep.Continue(ToolOutput{CallID: "external", Data: []byte("false"), Failed: true}, ToolOutput{CallID: rep.Calls[0].CallID, Data: []byte("true")})
	if err != nil || strings.Contains(string(raw(follow)), "opaque") {
		t.Fatal(err)
	}
	// Recovery serializes the private sidecar alongside the model frame.
	type executionFrame struct {
		Messages []Message
		Protocol *ProtocolState
	}
	frame := executionFrame{Messages: follow.Messages, Protocol: follow.protocol}
	var recovered executionFrame
	if err := json.Unmarshal(raw(frame), &recovered); err != nil {
		t.Fatal(err)
	}
	follow.Messages, follow.protocol = recovered.Messages, recovered.Protocol
	for _, key := range []string{"other-token", "other-model", "other-endpoint", "other-protocol", "other-provider", "tampered"} {
		modified := *m
		next := CloneRequest(follow)
		switch key {
		case "other-token":
			modified.cfg.APIKey = "other"
		case "other-model":
			modified.cfg.RemoteID = "other"
		case "other-endpoint":
			modified.cfg.Endpoint += "/other"
		case "other-protocol":
			modified.cfg.Protocol = "ollama"
		case "other-provider":
			modified.providerID = "other"
		case "tampered":
			next.Messages[1].Parts[1].Text = "{}"
		}
		if _, err := modified.Generate(ctx, next); !errors.Is(err, ErrDenied) {
			t.Fatal(key, err)
		}
	}
	final, err := m.Generate(ctx, follow)
	if err != nil || final.Text != "done" || final.StopReason != "stop" || count.Load() != 2 {
		t.Fatal(final, err, count.Load())
	}
}

func TestOllamaNativeToolAndStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.URL.Path != "/api/chat" || r.Method != "POST" {
			t.Error(r.URL)
		}
		buf, _ := io.ReadAll(r.Body)
		in := string(buf)
		for _, part := range []string{`"model":"test:7b"`, `"role":"system"`, `"images":["YQ=="]`, `"num_predict":72`, `"tools":[`} {
			if !strings.Contains(in, part) {
				t.Error(in)
			}
		}
		if strings.Contains(in, `"stream":false`) {
			io.WriteString(w, `{"model":"test:7b","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"echo","arguments":{"n":1}}},{"function":{"name":"echo","arguments":{"n":2}}}]},"done":true,"done_reason":"stop","prompt_eval_count":5,"eval_count":2}`)
			return
		}
		if strings.Count(in, `"tool_name":"echo"`) != 2 || !strings.Contains(in, `"arguments":{"n":1}`) {
			t.Error(in)
		}
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"all ","thinking":"private"},"done":false}`)
		fmt.Fprintln(w, `{"message":{"role":"assistant","content":"done"},"done":true,"prompt_eval_count":12,"eval_count":4}`)
	}))
	defer srv.Close()
	m, err := NewModel(ModelConfig{Protocol: "ollama", RemoteID: "test:7b", Endpoint: srv.URL, Vision: true, MaxOutputTokens: 72})
	if err != nil {
		t.Fatal(err)
	}
	req := exampleModelRequest()
	req.Messages[0].Parts = []Part{{Kind: "image", Ref: "data:image/png;base64,YQ=="}}
	first, err := m.Generate(t.Context(), req)
	if err != nil || len(first.Calls) != 2 || first.Calls[0].CallID == first.Calls[1].CallID || number(first.Usage.InputTokens) != 5 || first.StopReason != "tool_calls" {
		t.Fatal(first, err)
	}
	next, err := first.Continue(ToolOutput{CallID: first.Calls[1].CallID, Data: []byte("true")}, ToolOutput{CallID: first.Calls[0].CallID, Data: []byte("false"), Failed: true})
	if err != nil {
		t.Fatal(err)
	}
	var preview string
	final, err := m.Stream(t.Context(), next, func(d Delta) error { preview += d.Text; return nil })
	if err != nil || final.Text != "all done" || preview != final.Text || number(final.Usage.InputTokens) != 12 || number(final.Usage.OutputTokens) != 4 {
		t.Fatal(final, preview, err)
	}
}

func TestNativeStreamFailure(t *testing.T) {
	for _, protocol := range []string{"gemini", "ollama"} {
		t.Run(protocol, func(t *testing.T) {
			for _, mode := range []string{"abort", "disconnect", "limit", "success"} {
				t.Run(mode, func(t *testing.T) {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if protocol == "gemini" {
							writeMessagesEvents(w, `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"echo","args":{"x":1}}}]}}]}`)
							switch mode {
							case "limit":
								writeMessagesEvents(w, `{"candidates":[{"finishReason":"MAX_TOKENS"}]}`)
							case "success":
								writeMessagesEvents(w, `{"candidates":[{"finishReason":"STOP"}]}`)
							}
						} else {
							fmt.Fprintln(w, `{"message":{"tool_calls":[{"function":{"name":"echo","arguments":{"x":1}}}]},"done":false}`)
							switch mode {
							case "limit":
								fmt.Fprintln(w, `{"done":true,"done_reason":"length"}`)
							case "success":
								fmt.Fprintln(w, `{"done":true}`)
							}
						}
					}))
					defer srv.Close()
					m, err := NewModel(ModelConfig{Protocol: protocol, RemoteID: "test", Endpoint: srv.URL})
					if err != nil {
						t.Fatal(err)
					}
					rep, err := m.Stream(t.Context(), exampleModelRequest(), func(d Delta) error {
						if d.Kind != "tool_args" || d.CallID == "" {
							t.Error(d)
						}
						if mode == "abort" {
							return context.Canceled
						}
						return nil
					})
					want := map[string]error{"limit": ErrLimit, "abort": context.Canceled, "disconnect": io.ErrUnexpectedEOF}[mode]
					if !errors.Is(err, want) || (len(rep.Calls) == 1) != (mode == "success") {
						t.Fatal(rep, err)
					}
				})
			}
		})
	}
}

func TestGeminiContextOverflowClassification(t *testing.T) {
	const overflow = `{"error":{"code":400,"message":"BODY_MARKER The input token count (1057356) exceeds the maximum number of tokens allowed (1048576).","status":"INVALID_ARGUMENT"}}`
	checkProviderOverflowCases(t, func(srv *httptest.Server) *Model {
		m, err := NewModel(ModelConfig{Protocol: "gemini", Endpoint: srv.URL, RemoteID: "test", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}, []providerOverflowCase{
		{"maximum_tokens", 400, overflow, true},
		{"ordinary_400", 400, `{"error":{"code":400,"message":"BODY_MARKER API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT"}}`, false},
		{"payload_size_limit", 400, `{"error":{"code":400,"message":"BODY_MARKER Request payload size exceeds the limit: 20971520 bytes.","status":"INVALID_ARGUMENT"}}`, false},
		{"generic_too_long", 400, `{"error":{"code":400,"message":"BODY_MARKER prompt is too long","status":"INVALID_ARGUMENT"}}`, false},
		{"overflow_on_429", 429, overflow, false},
		{"overflow_on_500", 500, overflow, false},
		{"malformed", 400, `{"error":{"code":400,"message":"BODY_MARKER exceeds the maximum number of tokens"`, false},
		{"html", 400, `<html><body>BODY_MARKER Bad Request</body></html>`, false},
	})
}

func TestOllamaContextOverflowClassification(t *testing.T) {
	const overflow = `{"error":"BODY_MARKER the input length exceeds the context length"}`
	checkProviderOverflowCases(t, func(srv *httptest.Server) *Model {
		m, err := NewModel(ModelConfig{Protocol: "ollama", Endpoint: srv.URL, RemoteID: "test", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}, []providerOverflowCase{
		{"input_length_exceeds_context_length", 400, overflow, true},
		{"context_length_exceeded", 400, `{"error":"BODY_MARKER context length exceeded"}`, true},
		{"ordinary_400", 400, `{"error":"BODY_MARKER model not found"}`, false},
		{"generic_too_long", 400, `{"error":"BODY_MARKER prompt too long"}`, false},
		{"overflow_on_429", 429, overflow, false},
		{"overflow_on_500", 500, overflow, false},
		{"malformed", 400, `{"error":"BODY_MARKER context length exceeded"`, false},
		{"html", 400, `<html><body>BODY_MARKER Bad Request</body></html>`, false},
	})
}
