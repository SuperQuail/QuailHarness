package settings

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestPresetDiscoveryToStreamingModel(t *testing.T) {
	const credential = "offline-secret"
	cases := []struct {
		preset, remote, native, route, path string
	}{
		{"magpie", "auto/gpt-5", `"/v1/chat/completions","/v1/responses/"`, "openai-responses", "/responses"},
		{"magpie", "vendor/gpt-oss-1", `"/v1/responses","/v1/chat/completions"`, "", "/chat/completions"},
		{"magpie", "vendor/only", `"/v1/responses"`, "openai-responses", "/responses"},
		{"magpie", "auto/gpt-5", ``, "", "/chat/completions"},
		{"kimi-coding-plan", "kimi-for-coding", ``, "", "/messages"},
		{"opencode-go", "claude-demo", ``, "", "/messages"},
		{"opencode-go", "minimax-m4", ``, "", "/messages"},
		{"opencode-go", "qwen3", ``, "", "/messages"},
		{"opencode-go", "gemini-demo", ``, "", "/models/gemini-demo:streamGenerateContent"},
		{"opencode-go", "gpt-demo", ``, "", "/responses"},
		{"opencode-go", "deepseek-chat", `"/responses"`, "", "/chat/completions"},
		{"openrouter", "gpt-demo", `"/responses"`, "", "/chat/completions"},
		{"", "gpt-demo", `"/responses"`, "", "/chat/completions"},
	}
	for _, tc := range cases {
		t.Run(tc.preset+"/"+tc.remote+tc.path, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				catalog := r.Method == http.MethodGet
				wantDrawers := ""
				if catalog && tc.preset == "magpie" {
					wantDrawers = "1"
				}
				if r.Header.Get("X-Magpie-Drawers") != wantDrawers {
					t.Errorf("wrong Magpie header on %s", r.URL.Path)
				}
				session := r.Header.Get("X-OpenCode-Session")
				if tc.preset == "opencode-go" {
					if b, err := hex.DecodeString(session); err != nil || len(b) != 32 || r.UserAgent() != "QuailHarness" {
						t.Error("missing OpenCode session digest")
					}
				} else if session != "" {
					t.Error("unexpected OpenCode header")
				}
				auth, anthropic, gemini := "Bearer "+credential, "", ""
				if !catalog && tc.path == "/messages" {
					auth, anthropic = "", credential
					if r.Header.Get("anthropic-version") == "" {
						t.Error("missing API version")
					}
				} else if !catalog && strings.HasSuffix(tc.path, ":streamGenerateContent") {
					auth, gemini = "", credential
					if r.URL.Query().Get("alt") != "sse" {
						t.Error("Gemini stream missing alt=sse")
					}
				}
				if r.Header.Get("Authorization") != auth || r.Header.Get("x-api-key") != anthropic || r.Header.Get("x-goog-api-key") != gemini || strings.Contains(r.RequestURI, credential) {
					t.Error("wrong authentication binding")
				}
				if catalog {
					if r.URL.Path != "/gateway/v1/models" {
						t.Error(r.URL.Path)
					}
					fmt.Fprintf(w, `{"data":[{"id":%q,"kind":"image"},{"id":%q,"kind":"chat","magpie_label":"Selected","native_endpoints":[%s],"context_length":8000,"max_output_tokens":256,"modalities":{"input":["image"]},"supported_reasoning_levels":[{"effort":"high"}]}]}`, tc.remote, tc.remote, tc.native)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/gateway/v1"+tc.path {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if gemini == "" && (body["model"] != tc.remote || body["stream"] != true) {
					t.Error("request ID or stream option lost")
				}
				if tc.path == "/responses" && (body["store"] != false || body["input"] == nil || body["max_output_tokens"] != float64(256)) {
					t.Error("Responses payload lost input, storage policy or limit")
				}
				if tc.path == "/messages" && (body["messages"] == nil || body["max_tokens"] != float64(256)) {
					t.Error("Messages payload lost input or limit")
				}
				var effort any
				switch tc.path {
				case "/messages":
					config, _ := body["output_config"].(map[string]any)
					effort = config["effort"]
				case "/responses":
					config, _ := body["reasoning"].(map[string]any)
					effort = config["effort"]
				case "/chat/completions":
					effort = body["reasoning_effort"]
				default:
					config, _ := body["generationConfig"].(map[string]any)
					thinking, _ := config["thinkingConfig"].(map[string]any)
					if thinking["thinkingLevel"] == "HIGH" && config["maxOutputTokens"] == float64(256) {
						effort = "high"
					}
				}
				if effort != "high" {
					t.Errorf("missing reasoning effort for %s: %v", tc.path, body)
				}
				writePresetEvents(w, tc.path)
			}))
			defer srv.Close()
			// The connection ID deliberately differs from the selected template.
			p := runtimeProvider("second", ProtocolCompatible, srv.URL+"/gateway/v1/", true)
			p.Preset = tc.preset
			s := runtimeStore(t, runtimeDocument("", p), map[string]string{p.ID: credential})
			found, err := s.DiscoverDetails(t.Context(), p.ID, p.Protocol, p.URL, p.Preset, nil)
			if err != nil || len(found) != 1 {
				t.Fatalf("discover: %+v, %v", found, err)
			}
			d := found[0]
			if d.ID != tc.remote || d.Route != tc.route || d.Name != "Selected" || d.Vision == nil || !*d.Vision || d.Reasoning == nil || !*d.Reasoning {
				t.Fatalf("detail: %+v", d)
			}
			if len(d.ReasoningLevels) != 1 || d.ReasoningLevels[0] != "high" {
				t.Fatal("missing levels", d)
			}
			p.Models = []Model{{ID: "saved", Request: d.ID, Name: d.Name, Route: d.Route, Kind: d.Kind, Enabled: true, Vision: *d.Vision, Reasoning: *d.Reasoning, ReasoningLevels: d.ReasoningLevels, Context: d.Context, Output: d.Output}}
			runtimeSave(t, s, runtimeDocument("saved", p))
			m, err := s.ResolveModel(t.Context(), "saved")
			if err != nil {
				t.Fatal(err)
			}
			caps := runtimeCapability(t, m)
			if caps.RemoteID() != tc.remote || caps.ContextWindow() != 8000 || caps.MaxOutputTokens() != 256 || !caps.SupportsVision() || caps.ProtocolIdentity() == "" || strings.Contains(caps.ProtocolIdentity(), credential) {
				t.Error("resolved model lost limits, vision or identity")
			}
			var delta string
			request := runtimeChatRequest("hi")
			request.ReasoningEffort = "low"
			if _, err := core.Generate(t.Context(), m, request); !errors.Is(err, core.ErrUnsupported) || calls.Load() != 1 {
				t.Fatal("undeclared level reached provider", err)
			}
			request.ReasoningEffort = "high"
			reply, err := core.Stream(t.Context(), m, request, func(d core.Delta) error {
				delta += d.Text
				return nil
			})
			if err != nil || delta != "ok" || reply.Text != "ok" || calls.Load() != 2 {
				t.Fatalf("delta %q reply %q calls %d err %v", delta, reply.Text, calls.Load(), err)
			}
		})
	}
}

// Both Magpie routes must preserve the order and spelling of gateway extensions.
func TestPresetMagpieKeepsDeclaredReasoningLevels(t *testing.T) {
	const credential = "offline-secret"
	const declared = `[{"effort":"max"},"low",{"effort":"ULTRA"},"low",{"effort":"high"},"persistent",{"effort":"max"},{"effort":" Deep-Plus "},"Deep-Plus","default","bad value",null]`
	want := []string{"max", "low", "ultra", "high", "persistent", "Deep-Plus"}
	for _, tc := range []struct{ remote, native, route, path string }{
		{"vendor/mixed", `"/v1/chat/completions"`, "", "/chat/completions"},
		{"vendor/mixed", `"/v1/responses"`, "openai-responses", "/responses"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			probe := &runtimeProbe{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					if r.URL.Path != "/gateway/v1/models" || r.Header.Get("X-Magpie-Drawers") != "1" {
						t.Errorf("unexpected catalog request %s %s", r.Method, r.URL.Path)
					}
					fmt.Fprintf(w, `{"data":[{"id":%q,"kind":"chat","magpie_label":"Mixed","native_endpoints":[%s],"context_length":8000,"max_output_tokens":256,"modalities":{"input":["image"]},"supported_reasoning_levels":%s}]}`, tc.remote, tc.native, declared)
					return
				}
				probe.record(r)
				writePresetEvents(w, tc.path)
			}))
			t.Cleanup(srv.Close)
			p := runtimeProvider("second", ProtocolCompatible, srv.URL+"/gateway/v1/", true)
			p.Preset = "magpie"
			s := runtimeStore(t, runtimeDocument("", p), map[string]string{p.ID: credential})
			found, err := s.DiscoverDetails(t.Context(), p.ID, p.Protocol, p.URL, p.Preset, nil)
			if err != nil || len(found) != 1 {
				t.Fatalf("discover: %+v, %v", found, err)
			}
			d := found[0]
			if d.Route != tc.route || d.Vision == nil || !*d.Vision || d.Reasoning == nil || !*d.Reasoning {
				t.Fatalf("detail: %+v", d)
			}
			if strings.Join(d.ReasoningLevels, ",") != strings.Join(want, ",") {
				t.Fatalf("discovered levels: %v", d.ReasoningLevels)
			}
			p.Models = []Model{{ID: "saved", Request: d.ID, Name: d.Name, Route: d.Route, Kind: d.Kind, Enabled: true, Vision: *d.Vision, Reasoning: *d.Reasoning, ReasoningLevels: d.ReasoningLevels, Context: d.Context, Output: d.Output}}
			saved := runtimeSave(t, s, runtimeDocument("saved", p))
			if got := saved.Document.Catalog.Providers[0].Models[0].ReasoningLevels; strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("saved levels: %v", got)
			}
			m, err := s.ResolveModel(t.Context(), "saved")
			if err != nil {
				t.Fatal(err)
			}
			levels, ok := m.(interface{ SupportsReasoningEffort(string) bool })
			if !ok {
				t.Fatalf("model reports no levels: %T", m)
			}
			if !levels.SupportsReasoningEffort("") || levels.SupportsReasoningEffort("medium") {
				t.Error("resolved model lost or invented a level")
			}
			for _, level := range want {
				if !levels.SupportsReasoningEffort(level) {
					t.Errorf("resolved model dropped %q", level)
				}
				probe.reset()
				request := runtimeChatRequest("hi")
				request.ReasoningEffort = level
				reply, err := core.Stream(t.Context(), m, request, func(core.Delta) error { return nil })
				if err != nil || reply.Text != "ok" || probe.count() != 1 {
					t.Fatalf("level %q: %q %v %d", level, reply.Text, err, probe.count())
				}
				var body map[string]any
				if err := json.Unmarshal([]byte(probe.last().body), &body); err != nil {
					t.Fatal(err)
				}
				if probe.last().path != "/gateway/v1"+tc.path || body["model"] != tc.remote || body["stream"] != true || probe.last().auth != "Bearer "+credential {
					t.Errorf("unexpected request for %q: %+v", level, probe.last())
				}
				var effort any
				switch tc.path {
				case "/responses":
					reasoning, _ := body["reasoning"].(map[string]any)
					effort = reasoning["effort"]
					if len(reasoning) != 1 || body["store"] != false || body["input"] == nil || body["max_output_tokens"] != float64(256) {
						t.Errorf("Responses payload lost its effort, input or limit: %v", body)
					}
				default:
					effort = body["reasoning_effort"]
				}
				if effort != level {
					t.Errorf("level %q reached the wire as %v: %v", level, effort, body)
				}
			}
			probe.reset()
			reply, err := core.Stream(t.Context(), m, runtimeChatRequest("hi"), func(core.Delta) error { return nil })
			if err != nil || reply.Text != "ok" || probe.count() != 1 {
				t.Fatalf("default level: %q %v %d", reply.Text, err, probe.count())
			}
			if body := probe.last().body; strings.Contains(body, "reasoning_effort") || strings.Contains(body, "reasoning") {
				t.Errorf("an absent choice still sent an effort: %s", body)
			}
			probe.reset()
			request := runtimeChatRequest("hi")
			request.ReasoningEffort = "medium"
			_, err = core.Stream(t.Context(), m, request, func(core.Delta) error { return nil })
			if !errors.Is(err, core.ErrUnsupported) || probe.count() != 0 {
				t.Fatalf("undeclared level reached the provider: %v %d", err, probe.count())
			}
		})
	}
}

func writePresetEvents(w http.ResponseWriter, path string) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(event string) { fmt.Fprintf(w, "data: %s\n\n", event) }
	switch path {
	case "/messages":
		send(`{"type":"message_start","message":{"type":"message","role":"assistant","id":"a","content":[]}}`)
		send(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		send(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`)
		send(`{"type":"content_block_stop","index":0}`)
		send(`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`)
		send(`{"type":"message_stop"}`)
	case "/responses":
		send(`{"type":"response.reasoning_text.delta","delta":"private"}`)
		send(`{"type":"response.output_text.delta","delta":"ok"}`)
		send(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`)
	case "/chat/completions":
		send(`{"choices":[{"delta":{"content":"ok"}}]}`)
		send(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		send(`[DONE]`)
	default:
		send(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	}
}

func TestPresetCannotOverrideSafetyChecks(t *testing.T) {
	model := runtimeModel("m", "gpt-test", false, nil, nil)
	p := runtimeProvider("magpie", ProtocolCompatible, "https://example.invalid/v1", true, model)
	lookup := &Store{entries: map[string]secretEntry{p.ID: {Value: "offline-secret", Protocol: p.Protocol, URL: p.URL}}}
	for _, tc := range []struct{ preset, route string }{
		{"", "openai-responses"}, {"openrouter", "openai-responses"}, {"opencode-go", "gemini"},
		{"kimi-coding-plan", "openai-responses"}, {"magpie", "anthropic"}, {"magpie", "https://other.invalid"},
		{"unknown", ""}, {"ollama", ""}, {"anthropic", ""},
	} {
		p.Preset, p.Models[0].Route = tc.preset, tc.route
		if m, err := resolveModel(t.Context(), Snapshot{Document: runtimeDocument("m", p)}, lookup, "m"); !errors.Is(err, core.ErrInvalid) || m != nil {
			t.Errorf("accepted %+v: %T %v", tc, m, err)
		}
	}
	p.Preset, p.Models[0].Route = "magpie", "openai-responses"
	for _, tc := range []struct {
		kind              string
		provider, enabled bool
		want              error
	}{
		{KindEmbedding, true, true, ErrModelKind}, {KindChat, false, true, ErrProviderDisabled},
		{KindChat, true, false, ErrModelDisabled}, {KindChat, true, true, ErrCredentialMissing},
	} {
		p.Models[0].Kind, p.Enabled, p.Models[0].Enabled = tc.kind, tc.provider, tc.enabled
		if _, err := resolveModel(t.Context(), Snapshot{Document: runtimeDocument("m", p)}, nil, "m"); !errors.Is(err, tc.want) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := resolveModel(ctx, Snapshot{Document: runtimeDocument("m", p)}, lookup, "m"); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}
