package app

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

	"github.com/superquail/quailharness/core"
)

func TestGatewayResponsesContinuation(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("X-Magpie-Drawers") != "" {
			t.Error(r.URL.Path)
		}
		var body struct {
			Input []struct {
				Type, Output, Name string
				CallID             string `json:"call_id"`
			}
			Tools []responseTool
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if len(body.Tools) != 1 || body.Tools[0].Name != "echo" {
			t.Error(body)
		}
		switch calls.Add(1) {
		case 1:
			io.WriteString(w, `{"status":"completed","output":[{"type":"reasoning"},{"type":"function_call","name":"echo","call_id":"c1","arguments":"{}"}]}`)
		case 2:
			if len(body.Input) != 3 || body.Input[1].Type != "function_call" || body.Input[1].CallID != "c1" || body.Input[2].Type != "function_call_output" || body.Input[2].CallID != "c1" || body.Input[2].Output != "123" {
				t.Error(body)
			}
			io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":18,"input_tokens_details":{"cached_tokens":3},"output_tokens":2}}`)
		case 3:
			io.WriteString(w, `{"status":"incomplete","output":[{"type":"function_call","name":"echo","call_id":"c1","arguments":"{}"}]}`)
		case 4:
			io.WriteString(w, `{"status":"completed","output":[{"type":"function_call","name":"unknown","call_id":"c1","arguments":"{}"}]}`)
		default:
			t.Error("unexpected retry")
		}
	}))
	defer srv.Close()
	m := &responsesModel{cfg: core.ModelConfig{Endpoint: srv.URL + "/v1", RemoteID: "native", HTTPClient: srv.Client()}}
	req := core.Request{Messages: []core.Message{{Role: "user", Text: "begin"}}, Tools: []core.ToolDef{{Ref: core.ToolRef{Name: "echo", Version: "v1"}, Schema: json.RawMessage(`{"type":"object"}`)}}}
	reply, err := core.Generate(ctx, m, req)
	if err != nil || len(reply.Calls) != 1 || reply.Calls[0].Tool.Version != "v1" {
		t.Fatal(err, reply)
	}
	next, err := reply.Continue(core.ToolOutput{CallID: "c1", Data: json.RawMessage("123")})
	if err != nil {
		t.Fatal(err)
	}
	reply, err = core.Generate(ctx, m, next)
	if err != nil || reply.Text != "done" || reply.Usage.InputTokens == nil || *reply.Usage.InputTokens != 15 || reply.Usage.CacheReadTokens == nil || *reply.Usage.CacheReadTokens != 3 {
		t.Fatal(reply, err)
	}
	for _, cause := range []error{core.ErrInvalid, core.ErrDenied} {
		if _, err := core.Generate(ctx, m, req); !errors.Is(err, cause) {
			t.Fatal(err)
		}
	}
}

func TestPresetWireProtocols(t *testing.T) {
	cases := []struct{ preset, remote, protocol string }{
		{"opencode-go", "claude-demo", "anthropic"},
		{"opencode-go", "gemini-demo", "gemini"},
		{"opencode-go", "gpt-demo", "openai-responses"},
		{"opencode-go", "other", "openai-compatible"},
		{"kimi-coding-plan", "kimi-for-coding", "anthropic"},
		{"magpie", "auto/demo", "openai-compatible"},
	}
	for _, tc := range cases {
		p, err := BuiltinProvider(tc.preset)
		if err != nil || p.route(tc.remote, nil) != tc.protocol {
			t.Fatal(tc, err)
		}
	}
	for _, addr := range []string{"http://localhost:3425", "http://[::1]:3425/v1", "http://127.0.0.1:3425/v1/"} {
		p := Provider{Protocol: "openai", Endpoint: addr}
		if !p.magpie() {
			t.Fatal(addr)
		}
		p.Protocol = "anthropic"
		if p.magpie() {
			t.Fatal("overrode protocol", addr)
		}
	}
	if (Provider{Protocol: "openai", Endpoint: "http://localhost.example.test:3425/v1"}).magpie() {
		t.Fatal("unrelated host")
	}
}

func TestResponsesContextOverflowClassification(t *testing.T) {
	const overflow = `{"error":{"message":"BODY_MARKER Your input exceeds the context window of this model. Please adjust your input and try again.","type":"invalid_request_error","code":"context_length_exceeded"}}`
	cases := []struct {
		name     string
		status   int
		body     string
		overflow bool
	}{
		{"code", 400, overflow, true},
		{"maximum_context_length_message", 400, `{"error":{"message":"BODY_MARKER This model's maximum context length is 8192 tokens.","type":"invalid_request_error"}}`, true},
		{"ordinary_400", 400, `{"error":{"message":"BODY_MARKER invalid request","type":"invalid_request_error","code":"invalid_value"}}`, false},
		{"generic_too_long", 400, `{"error":{"message":"BODY_MARKER message too long","type":"invalid_request_error"}}`, false},
		{"overflow_code_on_429", 429, overflow, false},
		{"overflow_code_on_500", 500, overflow, false},
		{"malformed", 400, `{"error": BODY_MARKER`, false},
		{"html", 400, `<html><body>BODY_MARKER Bad Request</body></html>`, false},
		{"huge_html", 400, `<html><body>BODY_MARKER ` + strings.Repeat("x", 128<<10) + `</body></html>`, false},
	}
	req := core.Request{Messages: []core.Message{{Role: "user", Text: "begin"}}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer token" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			m := &responsesModel{cfg: core.ModelConfig{Endpoint: srv.URL + "/v1", RemoteID: "native", APIKey: "token", HTTPClient: srv.Client()}}
			_, err := m.Generate(t.Context(), req)
			if err == nil {
				t.Fatal("expected provider error")
			}
			if got := errors.Is(err, core.ErrContextOverflow); got != tc.overflow {
				t.Fatalf("errors.Is(err, core.ErrContextOverflow) = %v, want %v: %v", got, tc.overflow, err)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("%d", tc.status)) {
				t.Fatalf("error does not include HTTP status %d: %v", tc.status, err)
			}
			if strings.Contains(err.Error(), "BODY_MARKER") {
				t.Fatalf("error leaked provider response body: %v", err)
			}
		})
	}
}
