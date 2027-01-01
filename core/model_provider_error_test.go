package core

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestChatProviderErrorFrames(t *testing.T) {
	const generic = "model provider returned an error"
	for _, tc := range []struct{ name, fields, want string }{
		{"specific code wins", `"code":"insufficient_quota","type":"invalid_request_error"`, generic + ": quota"},
		{"rate", `"code":"rate_limit_exceeded"`, generic + ": rate_limit"},
		{"authentication", `"code":"invalid_api_key"`, generic + ": authentication"},
		{"access", `"type":"permission_error"`, generic + ": permission"},
		{"model", `"code":"model_not_found"`, generic + ": model_not_found"},
		{"request", `"code":null,"type":"invalid_request_error"`, generic + ": invalid_request"},
		{"context is diagnostic only", `"code":"context_length_exceeded","type":"invalid_request_error"`, generic + ": context_length"},
		{"overload", `"type":"overloaded_error"`, generic + ": overloaded"},
		{"server", `"code":"server_error"`, generic + ": server_error"},
		{"provider timeout", `"code":"request_timeout"`, generic + ": timeout"},
		{"unknown", `"code":"custom_PRIVATE","type":"PRIVATE"`, generic},
		{"empty", `"code":null,"type":""`, generic},
		{"suffix", `"code":"rate_limit_exceeded: PRIVATE","type":"server_error\nPRIVATE"`, generic},
		{"nested", `"code":{"code":"invalid_api_key"},"type":["permission_error"]`, generic},
		{"oversized", `"type":"server_error","padding":"` + strings.Repeat("x", 64<<10) + `"`, generic},
	} {
		for _, mode := range []string{"json", "sse", "stream-json"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				frame := `{"id":"PRIVATE_ID","model":"PRIVATE_MODEL","error":{` + tc.fields + `,"message":"PRIVATE_BODY invalid_api_key rate_limit_exceeded timeout","param":"PRIVATE_ARG","request_id":"PRIVATE_REQUEST"}}`
				if mode == "sse" {
					frame = "data: " + frame + "\n\ndata: [DONE]\n\n"
				}
				calls := 0
				client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(frame)), Request: req}, nil
				})}
				m, err := NewModel(ModelConfig{Protocol: "openai-compatible", RemoteID: "demo", Endpoint: "https://provider.invalid/v1", HTTPClient: client})
				if err != nil {
					t.Fatal(err)
				}
				var reply Reply
				if mode == "json" {
					reply, err = m.Generate(t.Context(), exampleModelRequest())
				} else {
					reply, err = m.Stream(t.Context(), exampleModelRequest(), func(Delta) error {
						t.Error("error frame produced a preview")
						return nil
					})
				}
				if err == nil || err.Error() != tc.want || errors.Is(err, ErrContextOverflow) || errors.Is(err, ErrDenied) {
					t.Fatalf("got %v, want %q without a local recovery signal", err, tc.want)
				}
				if calls != 1 || reply.RemoteRequestID != "" || reply.ModelID != "demo" || reply.Text != "" || len(reply.Calls) != 0 {
					t.Fatalf("failure returned provider data or retried, requests=%d", calls)
				}
			})
		}
	}
}

func TestChatProviderErrorAfterPartialCall(t *testing.T) {
	const stream = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":"echo","arguments":"{}"}}]}}]}

data: {"error":{"type":"rate_limit_error","message":"PRIVATE"}}

data: [DONE]

`
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(stream)), Request: req}, nil
	})}
	m, err := NewModel(ModelConfig{Protocol: "openai", RemoteID: "demo", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	var previews int
	reply, err := m.Stream(t.Context(), exampleModelRequest(), func(d Delta) error {
		previews++
		if d.Kind != "tool_args" || d.Text != "{}" {
			t.Error("unexpected preview")
		}
		return nil
	})
	if err == nil || err.Error() != "model provider returned an error: rate_limit" || previews != 1 || len(reply.Calls) != 0 || reply.continuation != nil {
		t.Fatalf("incomplete call after provider failure, previews=%d, err=%v", previews, err)
	}
}
