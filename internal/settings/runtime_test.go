package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

// runtimeProbe records what the runtime sent to a local provider, so a test can
// assert on the request a saved model produced.
type runtimeProbe struct {
	mu   sync.Mutex
	seen []runtimeRequest
}

type runtimeRequest struct {
	path      string
	auth      string
	apiKey    string
	geminiKey string
	body      string
}

func (p *runtimeProbe) record(r *http.Request) runtimeRequest {
	data, _ := io.ReadAll(r.Body)
	entry := runtimeRequest{
		path:      r.URL.Path,
		auth:      r.Header.Get("Authorization"),
		apiKey:    r.Header.Get("x-api-key"),
		geminiKey: r.Header.Get("x-goog-api-key"),
		body:      string(data),
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, entry)
	return entry
}

func (p *runtimeProbe) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.seen)
}

func (p *runtimeProbe) all() []runtimeRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]runtimeRequest(nil), p.seen...)
}

func (p *runtimeProbe) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = nil
}

func (p *runtimeProbe) last() runtimeRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.seen) == 0 {
		return runtimeRequest{}
	}
	return p.seen[len(p.seen)-1]
}

// runtimeCompletionServer answers one chat completion and records the request.
func runtimeCompletionServer(t *testing.T, reply string) (*httptest.Server, *runtimeProbe) {
	t.Helper()
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, reply)
	}))
	t.Cleanup(server.Close)
	return server, probe
}

// runtimeGeminiServer answers a Gemini generateContent or streaming call.
func runtimeGeminiServer(t *testing.T, reply string) (*httptest.Server, *runtimeProbe) {
	t.Helper()
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		body := fmt.Sprintf(`{"candidates":[{"content":{"role":"model","parts":[{"text":%q}]},"finishReason":"STOP"}]}`, reply)
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", body)
			return
		}
		if !strings.HasSuffix(r.URL.Path, ":generateContent") {
			t.Errorf("unexpected gemini path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	return server, probe
}

// runtimeAnthropicServer answers one Anthropic messages call.
func runtimeAnthropicServer(t *testing.T, reply string) (*httptest.Server, *runtimeProbe) {
	t.Helper()
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected anthropic path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test",`+
			`"content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`, reply)
	}))
	t.Cleanup(server.Close)
	return server, probe
}

func limit(value int) *int { return &value }

func key(value string) *string { return &value }

func runtimeProvider(id, protocol, url string, enabled bool, models ...Model) Provider {
	return Provider{ID: id, Name: id, Protocol: protocol, URL: url, Enabled: enabled, Models: models}
}

// runtimeModel is one enabled chat model with the capability flags a real
// catalog entry carries.
func runtimeModel(id, request string, vision bool, contextLimit, outputLimit *int) Model {
	return Model{
		ID:      id,
		Request: request,
		Name:    request,
		Kind:    KindChat,
		Enabled: true,
		Tools:   true,
		Vision:  vision,
		Context: contextLimit,
		Output:  outputLimit,
	}
}

// runtimeDocument keeps the rest of the document at its defaults, so a test
// only states the catalog it cares about.
func runtimeDocument(defaultModel string, providers ...Provider) Document {
	doc := DefaultDocument()
	doc.Catalog = Catalog{Providers: providers, DefaultModel: defaultModel}
	return doc
}

// runtimeStore opens a store in a temporary data directory and saves doc.
func runtimeStore(t *testing.T, doc Document, secrets map[string]string) *Store {
	t.Helper()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := store.Save(0, doc, secrets); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	return store
}

// runtimeSave writes doc as the next version, the way the settings page does.
func runtimeSave(t *testing.T, store *Store, doc Document) Snapshot {
	t.Helper()
	snap, err := store.Save(store.Snapshot().Version, doc, nil)
	if err != nil {
		t.Fatalf("save settings: %v", err)
	}
	return snap
}

func runtimeChatRequest(text string) core.Request {
	return core.Request{Messages: []core.Message{{Role: "user", Text: text}}}
}

// runtimeCapabilities is what core asks a model before a turn starts: images,
// context accounting and the connection identity of the measurements.
type runtimeCapabilities interface {
	SupportsVision() bool
	ContextWindow() int
	MaxOutputTokens() int
	ProtocolIdentity() string
	RemoteID() string
}

func runtimeCapability(t *testing.T, model core.LanguageModel) runtimeCapabilities {
	t.Helper()
	caps, ok := model.(runtimeCapabilities)
	if !ok {
		t.Fatalf("model reports no capabilities: %T", model)
	}
	return caps
}

// spyModel stands in for an explicit ENV fallback and records whether anything
// called it.
type spyModel struct{ calls atomic.Int32 }

func (s *spyModel) Generate(ctx context.Context, req core.Request) (core.Reply, error) {
	s.calls.Add(1)
	return core.Reply{Text: "spy", StopReason: "stop"}, ctx.Err()
}

func TestResolveModelCallsTheSavedProvider(t *testing.T) {
	server, probe := runtimeCompletionServer(t, "done")
	doc := runtimeDocument("m1", runtimeProvider("lab", ProtocolCompatible, server.URL, true,
		runtimeModel("m1", "demo-model", true, limit(32000), limit(1024))))
	store := runtimeStore(t, doc, map[string]string{"lab": "key-1"})

	model, err := store.ResolveModel(t.Context(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	client, ok := model.(*core.Model)
	if !ok {
		t.Fatalf("unexpected model type %T", model)
	}
	if !client.SupportsVision() || client.ContextWindow() != 32000 || client.MaxOutputTokens() != 1024 {
		t.Fatalf("capabilities lost: vision=%v context=%d output=%d",
			client.SupportsVision(), client.ContextWindow(), client.MaxOutputTokens())
	}
	reply, err := core.Generate(t.Context(), model, runtimeChatRequest("hi"))
	if err != nil || reply.Text != "done" {
		t.Fatalf("generate: %q %v", reply.Text, err)
	}
	got := probe.last()
	if probe.count() != 1 || got.path != "/v1/chat/completions" || got.auth != "Bearer key-1" {
		t.Fatalf("unexpected request: %+v", got)
	}
	if !strings.Contains(got.body, `"model":"demo-model"`) {
		t.Fatalf("model name lost: %s", got.body)
	}
}

// The runtime must not invent a session or smuggle a credential into a URL: the
// resolved client talks only to the saved endpoint with the saved credential.
func TestResolveModelNeverSendsAKeyToAnotherEndpoint(t *testing.T) {
	server, probe := runtimeCompletionServer(t, "done")
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, server.URL, true,
		runtimeModel("m1", "demo-model", false, nil, nil))), map[string]string{"lab": "key-1"})

	model, err := store.ResolveModel(t.Context(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.Generate(t.Context(), model, runtimeChatRequest("hi")); err != nil {
		t.Fatal(err)
	}
	if got := probe.last(); got.auth != "Bearer key-1" || strings.Contains(got.path, "key-1") {
		t.Fatalf("credential handling: %+v", got)
	}
}

func TestResolveModelRejectsUnusableModels(t *testing.T) {
	server, probe := runtimeCompletionServer(t, "done")
	cases := []struct {
		name    string
		doc     Document
		secrets map[string]string
		id      string
		want    error
	}{
		{
			name: "unknown model",
			doc: runtimeDocument("m1", runtimeProvider("lab", ProtocolCompatible, server.URL, true,
				runtimeModel("m1", "demo-model", false, nil, nil))),
			id:   "missing",
			want: ErrModelNotFound,
		},
		{
			name: "empty model id",
			doc:  runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, server.URL, true, runtimeModel("m1", "demo-model", false, nil, nil))),
			id:   "",
			want: ErrModelNotFound,
		},
		{
			name: "not a chat model",
			doc: runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, server.URL, true, Model{
				ID: "speak", Request: "tts-1", Name: "Synthesis", Kind: KindTTS, Enabled: true,
			})),
			id:   "speak",
			want: ErrModelKind,
		},
		{
			name: "provider disabled",
			doc: runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, server.URL, false,
				runtimeModel("m1", "demo-model", false, nil, nil))),
			id:   "m1",
			want: ErrProviderDisabled,
		},
		{
			name: "model disabled",
			doc: runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, server.URL, true, Model{
				ID: "m1", Request: "demo-model", Name: "Demo", Kind: KindChat, Enabled: false, Tools: true,
			})),
			id:   "m1",
			want: ErrModelDisabled,
		},
		{
			name: "hosted provider without credential",
			doc: runtimeDocument("", runtimeProvider("lab", ProtocolAnthropic, "https://api.example.invalid/v1", true,
				runtimeModel("m1", "claude-test", false, nil, nil))),
			id:   "m1",
			want: ErrCredentialMissing,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := runtimeStore(t, tc.doc, tc.secrets)
			model, err := store.ResolveModel(t.Context(), tc.id)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if model != nil {
				t.Fatalf("model resolved despite the error: %T", model)
			}
		})
	}
	if probe.count() != 0 {
		t.Fatalf("a rejected model still reached the provider: %d requests", probe.count())
	}
}

// A missing credential on a hosted provider is denied, not attempted.
func TestResolveModelDeniesHostedProviderWithoutCredential(t *testing.T) {
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolOpenAI, "https://api.example.invalid/v1", true,
		runtimeModel("m1", "gpt-test", false, nil, nil))), nil)
	_, err := store.ResolveModel(t.Context(), "m1")
	if !errors.Is(err, ErrCredentialMissing) || !errors.Is(err, core.ErrDenied) {
		t.Fatalf("unexpected error: %v", err)
	}
}

// A hosted provider with a stored credential resolves without any request: the
// client is built, nothing is dialled.
func TestResolveModelBuildsWithoutNetwork(t *testing.T) {
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolOpenAI, "https://api.example.invalid/v1", true,
		runtimeModel("m1", "gpt-test", false, nil, nil))), map[string]string{"lab": "key-1"})
	model, err := store.ResolveModel(t.Context(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if client, ok := model.(*core.Model); !ok || client.RemoteID() != "gpt-test" {
		t.Fatalf("unexpected model: %T", model)
	}
}

func TestResolveModelLocalEndpointsNeedNoCredential(t *testing.T) {
	server, probe := runtimeCompletionServer(t, "local")
	doc := runtimeDocument("m1", runtimeProvider("lab", ProtocolCompatible, server.URL, true,
		runtimeModel("m1", "demo-model", false, nil, nil)))
	store := runtimeStore(t, doc, nil)

	model, err := store.ResolveModel(t.Context(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if reply, err := core.Generate(t.Context(), model, runtimeChatRequest("hi")); err != nil || reply.Text != "local" {
		t.Fatalf("generate: %q %v", reply.Text, err)
	}
	if got := probe.last(); got.auth != "" {
		t.Fatalf("local endpoint received a credential: %+v", got)
	}
}

func TestResolveModelOllamaNeedsNoCredential(t *testing.T) {
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"local"},"done":true}`)
	}))
	t.Cleanup(server.Close)
	store := runtimeStore(t, runtimeDocument("m1", runtimeProvider("box", ProtocolOllama, server.URL, true,
		runtimeModel("m1", "qwen3", false, nil, nil))), nil)

	model, err := store.ResolveModel(t.Context(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := core.Generate(t.Context(), model, runtimeChatRequest("hi"))
	if err != nil || reply.Text != "local" {
		t.Fatalf("generate: %q %v", reply.Text, err)
	}
	if got := probe.last(); got.path != "/api/chat" || got.auth != "" {
		t.Fatalf("unexpected ollama request: %+v", got)
	}
}

// The store refuses to persist a bad endpoint, so the runtime's own endpoint
// and protocol checks are covered on a snapshot directly.
func TestResolveModelRejectsUnsafeEndpointAndProtocol(t *testing.T) {
	model := runtimeModel("m1", "demo-model", false, nil, nil)
	for name, provider := range map[string]Provider{
		"plain http host": runtimeProvider("lab", ProtocolCompatible, "http://api.example.invalid/v1", true, model),
		"userinfo":        runtimeProvider("lab", ProtocolCompatible, "https://user:pw@api.example.invalid/v1", true, model),
		"query":           runtimeProvider("lab", ProtocolCompatible, "https://api.example.invalid/v1?key=1", true, model),
		"fragment":        runtimeProvider("lab", ProtocolCompatible, "https://api.example.invalid/v1#x", true, model),
		"unsupported":     runtimeProvider("lab", "unknown-protocol", "https://api.example.invalid/v1", true, model),
	} {
		t.Run(name, func(t *testing.T) {
			snap := Snapshot{Document: runtimeDocument("m1", provider)}
			lookup := &Store{entries: map[string]secretEntry{"lab": {Value: "key-1", Protocol: provider.Protocol, URL: provider.URL}}}
			if _, err := resolveModel(t.Context(), snap, lookup, "m1"); err == nil {
				t.Fatal("unsafe endpoint or protocol resolved")
			}
		})
	}
}

// A configured default that is switched off is not reported as the default, and
// a store that was never configured reports nothing at all.
func TestDefaultReportsOnlyAUsableModel(t *testing.T) {
	empty := runtimeStore(t, DefaultDocument(), nil)
	if id, label := empty.Default(); id != "" || label != "" {
		t.Fatalf("empty store reported a default: %q %q", id, label)
	}
	server, _ := runtimeCompletionServer(t, "done")
	provider := runtimeProvider("lab", ProtocolCompatible, server.URL, true,
		runtimeModel("m1", "demo-model", false, nil, nil))
	store := runtimeStore(t, runtimeDocument("m1", provider), nil)
	id, label := store.Default()
	if id != "m1" || label != "demo-model" {
		t.Fatalf("unexpected default: %q %q", id, label)
	}
	provider.Enabled = false
	for _, snap := range []Snapshot{
		{Document: runtimeDocument("m1", provider)},
		{Document: runtimeDocument("m1", runtimeProvider("lab", ProtocolCompatible, server.URL, true, Model{
			ID: "m1", Request: "demo-model", Name: "Demo", Kind: KindChat, Enabled: false,
		}))},
		{Document: runtimeDocument("m1", runtimeProvider("lab", ProtocolCompatible, server.URL, true, Model{
			ID: "m1", Request: "speak", Name: "Synthesis", Kind: KindTTS, Enabled: true,
		}))},
	} {
		if id, label := defaultModel(snap); id != "" || label != "" {
			t.Fatalf("unusable default reported: %q %q", id, label)
		}
	}
}

func TestChatDefaultFollowsSelection(t *testing.T) {
	model := func(id string) Model { return runtimeModel(id, id, false, nil, nil) }
	off, voice := model("off"), model("voice")
	off.Enabled = false
	voice.Kind = KindTTS
	doc := runtimeDocument("",
		runtimeProvider("hidden", ProtocolCompatible, "https://hidden.invalid", false, model("hidden-chat")),
		runtimeProvider("first", ProtocolCompatible, "https://first.invalid", true, voice, off, model("one")),
		runtimeProvider("second", ProtocolCompatible, "https://second.invalid", true, model("two")))
	store := runtimeStore(t, doc, nil)
	check := func(want string) {
		t.Helper()
		c := store.Snapshot().Document.Catalog
		if c.DefaultModel != want || c.ApprovalModel != "" || c.ToolModel != "" || c.EmbeddingModel != "" {
			t.Fatalf("chat default = %q, want %q with no other bindings", c.DefaultModel, want)
		}
	}
	check("one")
	doc.Catalog.DefaultModel = "two"
	doc.Catalog.Providers[0].Enabled = true
	runtimeSave(t, store, doc)
	check("two")
	doc.Catalog.Providers[2].Models[0].Enabled = false
	runtimeSave(t, store, doc)
	check("hidden-chat")
	doc.Catalog.Providers = nil
	runtimeSave(t, store, doc)
	check("")
}

// A Bot holds one model and picks up a settings change on its next call.
func TestCurrentModelFollowsASettingsChange(t *testing.T) {
	serverA, probeA := runtimeCompletionServer(t, "from-a")
	serverB, probeB := runtimeAnthropicServer(t, "from-b")
	providers := []Provider{
		runtimeProvider("a", ProtocolCompatible, serverA.URL, true, runtimeModel("ma", "model-a", false, nil, nil)),
		runtimeProvider("b", ProtocolAnthropic, serverB.URL, true, runtimeModel("mb", "model-b", false, nil, nil)),
	}
	store := runtimeStore(t, runtimeDocument("ma", providers...), nil)
	live := store.CurrentModel(nil)
	if _, ok := live.(core.StreamingModel); !ok {
		t.Fatalf("current model is not a streaming model: %T", live)
	}
	reply, err := core.Generate(t.Context(), live, runtimeChatRequest("hi"))
	if err != nil || reply.Text != "from-a" || probeA.count() != 1 || probeB.count() != 0 {
		t.Fatalf("first call: %q %v %d %d", reply.Text, err, probeA.count(), probeB.count())
	}
	runtimeSave(t, store, runtimeDocument("mb", providers...))
	if id, label := store.Default(); id != "mb" || label != "model-b" {
		t.Fatalf("default did not change: %q %q", id, label)
	}
	reply, err = core.Generate(t.Context(), live, runtimeChatRequest("hi"))
	if err != nil || reply.Text != "from-b" || probeA.count() != 1 || probeB.count() != 1 {
		t.Fatalf("second call: %q %v %d %d", reply.Text, err, probeA.count(), probeB.count())
	}
	if got := probeB.last(); got.apiKey != "" || got.path != "/v1/messages" {
		t.Fatalf("anthropic request: %+v", got)
	}
}

// An unconfigured host fails clearly. It never reaches a provider and never
// pretends with a demo model.
func TestCurrentModelWithoutConfiguration(t *testing.T) {
	store := runtimeStore(t, DefaultDocument(), nil)
	live := store.CurrentModel(nil)
	for name, call := range map[string]func() error{
		"generate": func() error {
			_, err := core.Generate(t.Context(), live, runtimeChatRequest("hi"))
			return err
		},
		"stream": func() error {
			_, err := core.Stream(t.Context(), live, runtimeChatRequest("hi"), func(core.Delta) error { return nil })
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); !errors.Is(err, ErrNotConfigured) || !errors.Is(err, core.ErrInvalid) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
	caps := runtimeCapability(t, live)
	if caps.SupportsVision() || caps.ContextWindow() != 0 || caps.RemoteID() != "" {
		t.Fatal("unconfigured model reports capabilities")
	}
	if caps.ProtocolIdentity() == "" {
		t.Fatal("unconfigured model shares an empty identity")
	}
}

// An explicit host fallback, such as a model named by an environment variable,
// is used only while nothing is configured in settings.
func TestCurrentModelUsesExplicitFallbackOnlyWhenUnconfigured(t *testing.T) {
	spy := &spyModel{}
	store := runtimeStore(t, DefaultDocument(), nil)
	live := store.CurrentModel(spy)
	if _, err := core.Generate(t.Context(), live, runtimeChatRequest("hi")); err != nil || spy.calls.Load() != 1 {
		t.Fatalf("fallback not used: %v %d", err, spy.calls.Load())
	}

	// A configured default keeps the fallback out, even when the default is
	// broken and the fallback would have answered. The provider host does not
	// exist, so a request would fail as a transport error instead of reporting
	// the missing credential.
	providers := []Provider{runtimeProvider("lab", ProtocolOpenAI, "https://api.example.invalid/v1", true,
		runtimeModel("ma", "gpt-test", false, nil, nil))}
	store = runtimeStore(t, runtimeDocument("ma", providers...), nil)
	live = store.CurrentModel(spy)
	if _, err := core.Generate(t.Context(), live, runtimeChatRequest("hi")); !errors.Is(err, ErrCredentialMissing) {
		t.Fatalf("broken default did not report itself: %v", err)
	}
	if spy.calls.Load() != 1 {
		t.Fatalf("fallback replaced a broken default: %d", spy.calls.Load())
	}
}

func TestCurrentModelStreamsToolsAndImages(t *testing.T) {
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entry := probe.record(r)
		if !strings.Contains(entry.body, `"tools"`) || !strings.Contains(entry.body, `"image_url"`) {
			t.Errorf("request lost tools or images: %s", entry.body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"r","choices":[{"delta":{"content":"ok"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"id":"r","choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"echo","arguments":"{}"}}]}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"id":"r","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	store := runtimeStore(t, runtimeDocument("m1", runtimeProvider("lab", ProtocolCompatible, server.URL, true,
		runtimeModel("m1", "demo-model", true, limit(32000), limit(1024)))), nil)
	live := store.CurrentModel(nil)
	caps := runtimeCapability(t, live)
	if !caps.SupportsVision() || caps.ContextWindow() != 32000 || caps.MaxOutputTokens() != 1024 {
		t.Fatalf("capabilities lost: %v %d %d", caps.SupportsVision(), caps.ContextWindow(), caps.MaxOutputTokens())
	}
	req := core.Request{
		Messages: []core.Message{{Role: "user", Text: "draw", Parts: []core.Part{{Kind: "image", Ref: "data:image/png;base64,YQ=="}}}},
		Tools:    []core.ToolDef{{Ref: core.ToolRef{Name: "echo", Version: "1"}, Description: "Echo", Schema: json.RawMessage(`{"type":"object"}`)}},
	}
	var deltas []core.Delta
	reply, err := core.Stream(t.Context(), live, req, func(d core.Delta) error {
		deltas = append(deltas, d)
		return nil
	})
	if err != nil || reply.Text != "ok" || len(reply.Calls) != 1 || reply.Calls[0].CallID != "c1" {
		t.Fatalf("stream: %+v %v", reply, err)
	}
	if len(deltas) < 2 {
		t.Fatalf("deltas were not streamed: %+v", deltas)
	}
	if probe.count() != 1 || probe.last().auth != "" {
		t.Fatalf("unexpected requests: %d %+v", probe.count(), probe.last())
	}
}

// Saving settings must not interrupt a stream already on the wire.
func TestRunningStreamSurvivesASettingsSave(t *testing.T) {
	probeA := &runtimeProbe{}
	started := make(chan struct{})
	release := make(chan struct{})
	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeA.record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, `data: {"id":"r","choices":[{"delta":{"content":"start"}}]}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		close(started)
		<-release
		fmt.Fprint(w, `data: {"id":"r","choices":[{"delta":{"content":"end"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"id":"r","choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	t.Cleanup(serverA.Close)
	serverB, probeB := runtimeCompletionServer(t, "from-b")
	providers := []Provider{
		runtimeProvider("a", ProtocolCompatible, serverA.URL, true, runtimeModel("ma", "model-a", false, nil, nil)),
		runtimeProvider("b", ProtocolCompatible, serverB.URL, true, runtimeModel("mb", "model-b", false, nil, nil)),
	}
	store := runtimeStore(t, runtimeDocument("ma", providers...), nil)
	live := store.CurrentModel(nil)

	type result struct {
		reply core.Reply
		err   error
	}
	done := make(chan result, 1)
	go func() {
		var deltas []core.Delta
		reply, err := core.Stream(t.Context(), live, runtimeChatRequest("hi"), func(d core.Delta) error {
			deltas = append(deltas, d)
			return nil
		})
		done <- result{reply, err}
	}()
	<-started
	runtimeSave(t, store, runtimeDocument("mb", providers...))
	close(release)
	got := <-done
	if got.err != nil || got.reply.Text != "startend" {
		t.Fatalf("running stream was interrupted: %q %v", got.reply.Text, got.err)
	}
	if probeA.count() != 1 || probeB.count() != 0 {
		t.Fatalf("saving settings redirected a running stream: %d %d", probeA.count(), probeB.count())
	}
	if reply, err := core.Generate(t.Context(), live, runtimeChatRequest("hi")); err != nil || reply.Text != "from-b" {
		t.Fatalf("next call did not follow the new default: %q %v", reply.Text, err)
	}
}

// A continuation recorded by one provider must never be handed to another: the
// runtime refuses the turn instead of forwarding the previous provider's state.
func TestContinuationStaysWithItsProvider(t *testing.T) {
	serverA, probeA := runtimeGeminiServer(t, "gemini-ok")
	serverB, probeB := runtimeCompletionServer(t, "from-b")
	providers := []Provider{
		runtimeProvider("ga", ProtocolGemini, serverA.URL, true, runtimeModel("ma", "gemini-test", false, nil, nil)),
		runtimeProvider("ob", ProtocolCompatible, serverB.URL, true, runtimeModel("mb", "model-b", false, nil, nil)),
	}
	store := runtimeStore(t, runtimeDocument("ma", providers...), nil)
	live := store.CurrentModel(nil).(core.StreamingModel)
	model, err := store.ResolveModel(t.Context(), "ma")
	if err != nil {
		t.Fatal(err)
	}
	own := model.(*core.Model).ProtocolIdentity()
	stream := func(req core.Request) (core.Reply, error) {
		return live.Stream(t.Context(), req, func(core.Delta) error { return nil })
	}

	// Another provider's checkpoint is refused, and nothing is sent anywhere.
	foreign := runtimeChatRequest("hi").WithProtocol(&core.ProtocolState{Owner: "previous-provider"})
	if _, err := stream(foreign); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("foreign continuation was not refused: %v", err)
	}
	if probeA.count() != 0 || probeB.count() != 0 {
		t.Fatalf("foreign continuation reached a provider: %d %d", probeA.count(), probeB.count())
	}

	// The same provider may continue its own conversation.
	reply, err := stream(runtimeChatRequest("hi").WithProtocol(&core.ProtocolState{Owner: own}))
	if err != nil || reply.Text != "gemini-ok" || probeA.count() != 1 {
		t.Fatalf("own continuation: %q %v %d", reply.Text, err, probeA.count())
	}

	// After the default moves to another provider, the recorded checkpoint is
	// refused instead of travelling to the new provider.
	runtimeSave(t, store, runtimeDocument("mb", providers...))
	if _, err := stream(runtimeChatRequest("hi").WithProtocol(&core.ProtocolState{Owner: own})); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("continuation crossed providers: %v", err)
	}
	if probeB.count() != 0 || probeA.count() != 1 {
		t.Fatalf("continuation crossed providers: %d %d", probeA.count(), probeB.count())
	}
}

// The wrapper refuses an empty stream consumer instead of reporting a finished
// turn.
func TestCurrentModelStreamNeedsAConsumer(t *testing.T) {
	server, _ := runtimeCompletionServer(t, "done")
	store := runtimeStore(t, runtimeDocument("m1", runtimeProvider("lab", ProtocolCompatible, server.URL, true,
		runtimeModel("m1", "demo-model", false, nil, nil))), nil)
	live := store.CurrentModel(nil)
	if _, err := live.(core.StreamingModel).Stream(t.Context(), runtimeChatRequest("hi"), nil); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("unexpected error: %v", err)
	}
}
