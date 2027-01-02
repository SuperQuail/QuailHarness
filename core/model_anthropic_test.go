package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func anthropicFixture(t *testing.T, handler http.HandlerFunc) *Model {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client, err := NewModel(ModelConfig{Protocol: "anthropic-messages", RemoteID: "test", MaxOutputTokens: 256, HTTPClient: srv.Client(), Endpoint: srv.URL + "/v1/messages", Vision: true})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func writeMessagesEvents(w io.Writer, events ...string) {
	for _, event := range events {
		fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

func TestMessagesCacheOnlyOnNativeAnthropic(t *testing.T) {
	for _, protocol := range []string{"anthropic", "anthropic-messages", "gemini", "ollama"} {
		m := &Model{cfg: ModelConfig{Protocol: protocol}}
		body, _, err := m.prepareMessages(Request{Messages: []Message{{Role: "system", Text: "Review"}, {Role: "user", Text: "task"}}}, false)
		if err != nil || body.System != "Review" || (body.CacheControl["type"] == "ephemeral") != (protocol == "anthropic") {
			t.Fatal(protocol, body, err)
		}
		b, err := json.Marshal(body)
		if err != nil || strings.Contains(string(b), `"cache_control"`) != (protocol == "anthropic") {
			t.Fatal(protocol, string(b), err)
		}
	}
}

const messagesStarted = `{"type":"message_start","message":{"type":"message","role":"assistant","id":"response","model":"served","content":[],"usage":{"input_tokens":4,"output_tokens":1,"cache_read_input_tokens":5,"cache_creation_input_tokens":3}}}`

func TestAnthropicInterleavedCallsAndFollowup(t *testing.T) {
	ctx := t.Context()
	m := anthropicFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/messages" || r.Header.Get("anthropic-version") == "" || r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		var in messagesInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		if in.System != "Review" || in.Model != "test" || in.MaxTokens != 256 || len(in.Tools) != 1 || string(in.Tools[0].Schema) != `{"type":"object"}` || len(in.Messages) == 0 || len(in.Messages[0].Content) != 2 {
			t.Error(in)
			return
		}
		if in.Messages[0].Content[0].Text != "hello" || in.Messages[0].Content[1].Source["media_type"] != "image/png" || in.Messages[0].Content[1].Source["data"] != "YQ==" {
			t.Error(in.Messages[0])
			return
		}
		name := in.Tools[0].Name
		if !messagesName.MatchString(name) || name == "internal.echo" {
			t.Error(name)
			return
		}
		if !in.Stream {
			if len(in.Messages) != 3 || in.Messages[1].Role != "assistant" || len(in.Messages[1].Content) != 3 || in.Messages[2].Role != "user" || len(in.Messages[2].Content) != 2 {
				t.Error(in)
				return
			}
			calls, results := in.Messages[1].Content, in.Messages[2].Content
			if calls[0].Text != "checking" || calls[1].Name != name || calls[1].ID != "a" || string(calls[1].Input) != `{"a":1}` || calls[2].ID != "b" || string(calls[2].Input) != `{"b":2}` || results[0].ToolUseID != "a" || results[0].Content != "true" || results[1].ToolUseID != "b" || !results[1].IsError {
				t.Error(calls, results)
			}
			io.WriteString(w, `{"type":"message","role":"assistant","id":"finished","content":[{"type":"text","text":"all "},{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":7,"output_tokens":2}}`)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		writeMessagesEvents(w, messagesStarted,
			`{"type":"ping"}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"checking"}}`,
			`{"type":"content_block_stop","index":0}`,
			fmt.Sprintf(`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"a","name":%q,"input":{}}}`, name),
			fmt.Sprintf(`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"b","name":%q,"input":{}}}`, name),
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`,
			`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"b\":2}"}}`,
			`{"type":"content_block_stop","index":2}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{},"usage":{"output_tokens":3}}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":6}}`,
			`{"type":"message_stop"}`)
	})
	req := exampleModelRequest()
	req.Tools[0].Ref.Name = "internal.echo"
	req.Messages[0].Parts = []Part{{Kind: "image", Ref: "data:image/png;base64,YQ=="}}
	var ds []Delta
	first, err := m.Stream(ctx, req, func(d Delta) error {
		ds = append(ds, d)
		return nil
	})
	if err != nil || len(ds) != 4 || ds[2].Index != 2 || ds[2].CallID != "b" || len(first.Calls) != 2 || first.Calls[0].Tool != req.Tools[0].Ref || first.Text != "checking" || first.StopReason != "tool_calls" || first.ModelID != "served" || first.RemoteRequestID != "response" || number(first.Usage.InputTokens) != 4 || number(first.Usage.OutputTokens) != 6 || number(first.Usage.CacheWriteTokens) != 3 || number(first.Usage.CacheReadTokens) != 5 {
		t.Fatal(err, first, ds)
	}
	follow, err := first.Continue(ToolOutput{CallID: "b", Data: []byte("false"), Failed: true}, ToolOutput{CallID: "a", Data: []byte("true")})
	if err != nil {
		t.Fatal(err)
	}
	final, err := m.Generate(ctx, follow)
	if err != nil || final.Text != "all done" || final.StopReason != "stop" || len(final.Parts) != 2 || final.RemoteRequestID != "finished" {
		t.Fatal(err, final)
	}
}

func TestAnthropicRejectIncomplete(t *testing.T) {
	const open = `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"echo","input":{}}}`
	const arg = `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`
	const end = `{"type":"content_block_stop","index":0}`
	const finish = `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`
	const stop = `{"type":"message_stop"}`
	cancel := errors.New("consumer cancellation")
	for _, tt := range []struct {
		name           string
		events         []string
		consumer, want error
	}{
		{"no_stop", []string{open, arg, end, finish}, nil, io.ErrUnexpectedEOF},
		{"unclosed", []string{open, arg, finish, stop}, nil, io.ErrUnexpectedEOF},
		{"cancel", []string{open, arg, end, finish, stop}, cancel, cancel},
		{"double_closed", []string{open, end, end, finish, stop}, nil, ErrInvalid},
		{"malformed", []string{open, strings.Replace(arg, "{}", "{", 1), end, finish, stop}, nil, ErrInvalid},
		{"missing_finish", []string{open, end, stop}, nil, io.ErrUnexpectedEOF},
		{"unknown_name", []string{strings.Replace(open, "echo", "missing", 1), end, finish, stop}, nil, ErrDenied},
		{"truncated", []string{open, arg, end, strings.Replace(finish, "tool_use", "max_tokens", 1), stop}, nil, ErrLimit},
		{"refusal", []string{strings.Replace(finish, "tool_use", "refusal", 1), stop}, nil, ErrDenied},
		{"mismatched_end", []string{open, arg, end, strings.Replace(finish, "tool_use", "end_turn", 1), stop}, nil, ErrInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := anthropicFixture(t, func(w http.ResponseWriter, r *http.Request) {
				writeMessagesEvents(w, messagesStarted)
				writeMessagesEvents(w, tt.events...)
			})
			reply, err := m.Stream(t.Context(), exampleModelRequest(), func(Delta) error { return tt.consumer })
			if !errors.Is(err, tt.want) || len(reply.Calls) > 0 || len(reply.Parts) > 0 || reply.Text != "" || number(reply.Usage.InputTokens) != 4 || reply.RemoteRequestID != "response" {
				t.Fatal(reply, err)
			}
		})
	}
}

func TestAnthropicNonstreamToolAndImageValidation(t *testing.T) {
	m := anthropicFixture(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"type":"message","id":"req","role":"assistant","content":[{"type":"tool_use","id":"call","name":"echo","input":{"ok":true}},{"type":"text","text":"done"}],"stop_reason":"tool_use"}`)
	})
	reply, err := m.Generate(t.Context(), exampleModelRequest())
	if err != nil || len(reply.Calls) != 1 || reply.Calls[0].Tool.Version != "1" || reply.Parts[0].Kind != "tool_call" || reply.Parts[1].Text != "done" {
		t.Fatal(reply, err)
	}
	req := exampleModelRequest()
	req.Messages[0].Parts = []Part{{Kind: "image", Ref: "file:///private.png"}}
	if _, err = m.Generate(t.Context(), req); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	req.Messages[0].Parts = []Part{{Kind: "image", Ref: "data:image/png;base64,invalid"}}
	if _, err = m.Generate(t.Context(), req); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	req = exampleModelRequest()
	req.Messages = append(req.Messages, Message{Role: "tool", Parts: []Part{{Kind: "tool_result", CallID: "wrong"}}})
	if _, err = m.Generate(t.Context(), req); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestOpenAICachedPrompt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"prompt_tokens_details":{"cached_tokens":8},"completion_tokens":2}}`)
	}))
	defer srv.Close()
	m, err := NewModel(ModelConfig{Protocol: "openai", Endpoint: srv.URL, RemoteID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Chat(t.Context(), "hi")
	if err != nil || number(r.Usage.CacheReadTokens) != 8 || number(r.Usage.InputTokens) != 3 || number(r.Usage.OutputTokens) != 2 {
		t.Fatal(r, err)
	}
}

func TestAnthropicContextOverflowClassification(t *testing.T) {
	const overflow = `{"type":"error","error":{"type":"invalid_request_error","message":"BODY_MARKER prompt is too long: 207047 tokens > 200000 maximum"},"request_id":"req_1"}`
	checkProviderOverflowCases(t, func(srv *httptest.Server) *Model {
		m, err := NewModel(ModelConfig{Protocol: "anthropic-messages", RemoteID: "test", MaxOutputTokens: 256, HTTPClient: srv.Client(), Endpoint: srv.URL + "/v1/messages"})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}, []providerOverflowCase{
		{"invalid_request_prompt_too_long", 400, overflow, true},
		{"ordinary_invalid_request", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"BODY_MARKER max_tokens must be positive"},"request_id":"req_1"}`, false},
		{"wrong_error_type", 400, `{"type":"error","error":{"type":"overloaded_error","message":"BODY_MARKER prompt is too long"},"request_id":"req_1"}`, false},
		{"overflow_on_429", 429, overflow, false},
		{"overflow_on_500", 500, overflow, false},
		{"malformed", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"BODY_MARKER prompt is too long"`, false},
		{"html", 400, `<html><body>BODY_MARKER Bad Request</body></html>`, false},
	})
}
