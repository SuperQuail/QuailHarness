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
	"testing"

	"github.com/superquail/quailharness/core/prompt"
)

func exampleModelRequest() Request {
	return Request{
		Instructions: []prompt.Block{{ID: "system", Content: "Review"}},
		Messages:     []Message{{Role: "user", Text: "hello"}},
		Tools:        []ToolDef{{Ref: ToolRef{Name: "echo", Version: "1"}, Description: "Echo", Schema: []byte(`{"type":"object"}`)}},
	}
}

func TestModelContinuation(t *testing.T) {
	m, err := NewModel(ModelConfig{Protocol: "mock", RemoteID: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	text, err := m.Chat(t.Context(), "hello")
	if err != nil || text.Text != "hello" || text.StopReason != "stop" || text.Usage.CostMicroUSD == nil {
		t.Fatal(text, err)
	}
	if _, err = text.Continue(); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	req := exampleModelRequest()
	first, err := m.Generate(t.Context(), req)
	if err != nil || len(first.Calls) != 1 || first.StopReason != "tool_calls" {
		t.Fatal(first, err)
	}
	id := first.Calls[0].CallID
	first.Parts[0].CallID = "mutated"
	first.Calls[0].Args[0] = '?'
	req.Tools[0].Schema[0] = '?'
	req.Messages[0].Text = "mutated"
	out := ToolOutput{CallID: id, Data: json.RawMessage(`{"text":"hello"}`)}
	next, err := first.Continue(out)
	if err != nil || len(next.Messages) != 3 || next.Messages[0].Text != "hello" || next.Messages[1].Parts[0].CallID != id || next.Messages[1].Parts[0].Text != string(out.Data) || next.Messages[2].Parts[0].CallID != id || !json.Valid(next.Tools[0].Schema) {
		t.Fatal(next, err)
	}
	next.Messages[1].Parts[0].CallID = "mutated"
	again, err := first.Continue(out)
	if err != nil || again.Messages[1].Parts[0].CallID != id {
		t.Fatal(again, err)
	}
	final, err := m.Generate(t.Context(), again)
	if err != nil || final.Text != string(out.Data) || len(final.Calls) > 0 {
		t.Fatal(final, err)
	}
}

type proxyClientForTest struct{ fn ModelFunc }

func (m proxyClientForTest) Generate(ctx context.Context, req Request) (Reply, error) {
	return m.fn(ctx, req)
}

func TestCustomModelValidation(t *testing.T) {
	req := exampleModelRequest()
	for _, tc := range []struct {
		name string
		call ProposedCall
		want error
	}{
		{"no-id", ProposedCall{Tool: req.Tools[0].Ref, Args: []byte("{}")}, ErrInvalid},
		{"unknown", ProposedCall{CallID: "1", Tool: ToolRef{Name: "not-in-list"}, Args: []byte("{}")}, ErrDenied},
		{"unknown-version", ProposedCall{CallID: "1", Tool: ToolRef{Name: "echo", Version: "2"}, Args: []byte("{}")}, ErrDenied},
		{"bad-args", ProposedCall{CallID: "1", Tool: req.Tools[0].Ref, Args: []byte("[1]")}, ErrInvalid},
		{"valid", ProposedCall{CallID: "1", Tool: ToolRef{Name: "echo"}, Args: []byte("{}")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := proxyClientForTest{func(_ context.Context, in Request) (Reply, error) {
				in.Messages[0].Text = "mutated"
				return Reply{Calls: []ProposedCall{tc.call}}, nil
			}}
			rep, err := Generate(t.Context(), client, req)
			if !errors.Is(err, tc.want) {
				t.Fatal(rep, err)
			}
			if tc.want == nil {
				if rep.Calls[0].Tool != req.Tools[0].Ref {
					t.Fatal(rep)
				}
				cont, err := rep.Continue(ToolOutput{CallID: "1", Data: []byte("true")})
				if err != nil || cont.Messages[0].Text != "hello" {
					t.Fatal(cont, err)
				}
			}
		})
	}
}

func TestModelChatStreamAndFollowup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer example" {
			t.Errorf("unexpected request: %v", r.URL)
		}
		var body chatInput
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Model != "demo" || body.Messages[0].Content != "Review" || body.Tools[0].Function.Name != "echo" {
			t.Error(body)
		}
		if !body.Stream {
			if len(body.Messages) != 5 || body.Messages[2].Calls[1].Function.Arguments != `{"b":2}` || body.Messages[3].CallID != "a" || body.Messages[4].CallID != "b" || body.Messages[4].Content != `{"failed":true,"data":false}` {
				t.Error(body)
			}
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `: comment

data: {"id":"response","choices":[{"delta":{"content":"ok"}}]}

data: {"id":"response","choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"echo","arguments":"{\"a\":"}},{"index":1,"id":"b","function":{"name":"echo","arguments":"{\"b\":"}}]}}]}

data: {"id":"response","choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"2}"}},{"index":0,"function":{"arguments":"1}"}}]}}]}

data: {"id":"response","choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: {"id":"response","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":4}}

data: [DONE]

`)
	}))
	defer server.Close()
	m, err := NewModel(ModelConfig{Protocol: "openai-compatible", RemoteID: "demo", Endpoint: server.URL, APIKey: "example", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	var deltas []Delta
	rep, err := m.Stream(t.Context(), exampleModelRequest(), func(d Delta) error { deltas = append(deltas, d); return nil })
	if err != nil || rep.Text != "ok" || len(rep.Calls) != 2 || string(rep.Calls[0].Args) != `{"a":1}` || string(rep.Calls[1].Args) != `{"b":2}` || len(deltas) != 5 || deltas[3].CallID != "b" || *rep.Usage.InputTokens != 9 || *rep.Usage.OutputTokens != 4 || rep.Usage.UnknownCount != 1 {
		t.Fatal(rep, deltas, err)
	}
	a := ToolOutput{CallID: "a", Data: []byte("true")}
	b := ToolOutput{CallID: "b", Data: []byte("false"), Failed: true}
	for _, bad := range [][]ToolOutput{{a}, {a, a}, {a, {CallID: "other", Data: []byte("null")}}, {a, {CallID: "b", Data: []byte("invalid")}}} {
		if _, err := rep.Continue(bad...); !errors.Is(err, ErrInvalid) {
			t.Fatal(bad, err)
		}
	}
	req, err := rep.Continue(b, a)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := m.Generate(t.Context(), req)
	if err != nil || reply.Text != "done" {
		t.Fatal(reply, err)
	}
}

func TestModelStreamInterruption(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected authorization")
		}
		fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"content":"partial"}}]}`+"\n\n")
	}))
	defer server.Close()
	m, err := NewModel(ModelConfig{Protocol: "openai", RemoteID: "demo", Endpoint: server.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("cancelled by consumer")
	for _, cause := range []error{nil, stop} {
		seen := false
		reply, err := m.Stream(t.Context(), exampleModelRequest(), func(d Delta) error { seen = true; return cause })
		want := cause
		if cause == nil {
			want = io.ErrUnexpectedEOF
		}
		if !seen || !errors.Is(err, want) || reply.Text != "" || len(reply.Calls) != 0 {
			t.Fatal(seen, reply, err)
		}
	}
}

func TestModelCapabilitiesAndErrors(t *testing.T) {
	if _, err := NewModel(ModelConfig{Protocol: "nope", RemoteID: "unknown"}); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/custom/chat/completions" {
			t.Error(r.URL.Path)
		}
		http.Error(w, "sensitive detail", http.StatusTooManyRequests)
	}))
	defer server.Close()
	m, err := NewModel(ModelConfig{Protocol: "openai", Endpoint: server.URL + "/custom/chat/completions", RemoteID: "test"})
	if err != nil || m.SupportsVision() {
		t.Fatal(err)
	}
	req := exampleModelRequest()
	req.Messages[0].Parts = []Part{{Kind: "image", Ref: "https://example.test/img.png"}}
	if _, err = m.Generate(t.Context(), req); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err = m.Chat(t.Context(), "test"); err == nil || strings.Contains(err.Error(), "sensitive detail") || !strings.Contains(err.Error(), "429") {
		t.Fatal(err)
	}
}

type providerOverflowCase struct {
	name     string
	status   int
	body     string
	overflow bool
}

// checkProviderOverflowCases runs one Chat call per case against a fresh local
// provider. Every body carries BODY_MARKER so a leaked response is detected.
func checkProviderOverflowCases(t *testing.T, makeModel func(*httptest.Server) *Model, cases []providerOverflowCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			m := makeModel(srv)
			_, err := m.Chat(t.Context(), "hello")
			if err == nil {
				t.Fatal("expected provider error")
			}
			if got := errors.Is(err, ErrContextOverflow); got != tc.overflow {
				t.Fatalf("errors.Is(err, ErrContextOverflow) = %v, want %v: %v", got, tc.overflow, err)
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

func TestOpenAIContextOverflowClassification(t *testing.T) {
	const (
		codeBody    = `{"error":{"message":"BODY_MARKER input is too long","type":"invalid_request_error","code":"context_length_exceeded"}}`
		messageBody = `{"error":{"message":"BODY_MARKER This model's maximum context length is 8192 tokens.","type":"invalid_request_error","code":null}}`
		windowBody  = `{"error":{"message":"BODY_MARKER Your input exceeds the context window of this model. Please adjust your input and try again.","type":"invalid_request_error"}}`
	)
	checkProviderOverflowCases(t, func(srv *httptest.Server) *Model {
		m, err := NewModel(ModelConfig{Protocol: "openai", Endpoint: srv.URL, RemoteID: "test", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}, []providerOverflowCase{
		{"code", 400, codeBody, true},
		{"maximum_context_length_message", 400, messageBody, true},
		{"context_window_message", 400, windowBody, true},
		{"ordinary_400", 400, `{"error":{"message":"BODY_MARKER invalid request","type":"invalid_request_error","code":"invalid_value"}}`, false},
		{"generic_too_long", 400, `{"error":{"message":"BODY_MARKER message too long","type":"invalid_request_error"}}`, false},
		{"overflow_code_on_429", 429, codeBody, false},
		{"overflow_code_on_500", 500, codeBody, false},
		{"malformed", 400, `{"error": BODY_MARKER`, false},
		{"html", 400, `<html><body>BODY_MARKER Bad Request</body></html>`, false},
		{"huge_html", 400, `<html><body>BODY_MARKER ` + strings.Repeat("x", 128<<10) + `</body></html>`, false},
	})
}

// countingBody records how many bytes an adapter reads from an error response.
type countingBody struct {
	reader io.Reader
	read   int
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	b.read += n
	return n, err
}

func (b *countingBody) Close() error { return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestProviderErrorBodyReadIsBounded(t *testing.T) {
	body := &countingBody{reader: strings.NewReader(`{"error":{"code":"context_length_exceeded","message":"` + strings.Repeat("x", 1<<20) + `"}}`)}
	m, err := NewModel(ModelConfig{Protocol: "openai", Endpoint: "https://provider.test/v1", RemoteID: "test", HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: body, Request: req}, nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Chat(t.Context(), "hello"); err == nil || errors.Is(err, ErrContextOverflow) {
		t.Fatalf("truncated error body must not be classified: %v", err)
	}
	if body.read > 64<<10 {
		t.Fatalf("read %d bytes of provider error body, want at most 64KiB", body.read)
	}
}
