package settings

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/superquail/quailharness/app"
)

func TestDesktopPresetsMirrorApp(t *testing.T) {
	presets, source := BuiltinPresets(), app.BuiltinProviders()
	if len(presets) != 16 || len(source) != len(presets) {
		t.Fatalf("desktop %d vs App %d", len(presets), len(source))
	}
	for i, p := range presets {
		wire, err := coreProtocol(p.Protocol)
		if err != nil || wire != source[i].Protocol || p.Protocol == "openai-compatible" ||
			p.ID != source[i].ID || p.Name != source[i].Name || p.URL != source[i].Endpoint ||
			p.Preset != source[i].Preset || p.Enabled || len(p.Models) != 0 {
			t.Errorf("desktop %+v vs App %+v", p, source[i])
		}
	}
	presets[0].Name = "modified"
	if BuiltinPresets()[0].Name != source[0].Name {
		t.Fatal("templates share state")
	}
}

func TestModelDetailMetadata(t *testing.T) {
	cases := []struct {
		protocol, path, body string
		want                 []ModelDetail
	}{
		{ProtocolCompatible, "/v1/models", `{"data":[
			{"id":"auto/gpt-5","magpie_label":"Agent","name":"other","kind":"chat","tool_call":false,"supports_vision":false,"reasoning":false,"supported_parameters":["tools","reasoning"],"input_modalities":["image"],"reasoning_levels":["high"],"context_window":32000,"max_output_tokens":2048},
			{"id":"openrouter/a","name":"A","architecture":{"input_modalities":["text","image"],"output_modalities":["text","image"]},"context_length":64000,"top_provider":{"max_completion_tokens":512},"supported_parameters":["tools","reasoning_effort"]},
			{"id":"custom","display_name":"B","capabilities":{"tools":true,"vision":false,"reasoning":true},"limit":{"context":100,"output":101}},
			{"id":"deepseek-flash","effort":{"supported_levels":["low","high","max"],"default_level":"high"}},
			{"id":"opaque","context_window":10000001,"max_output_tokens":3.5,"tools":"true","vision":42,"reasoning":{},"route":"openai-responses"},
			{"id":"image-only","output_modalities":["image"]},{"id":"draw","kind":"image"},
			{"id":"draw-only","architecture":{"modality":"text->image"}},
			{"id":"gpt-image-1"},{"id":"dall-e-3"},{"id":"image-endpoint","native_endpoints":["/v1/images/generations"]},
			{"id":"alias","type":"speech_to_text","tools":true,"max_input_tokens":123},
			{"id":"whisper-test","kind":"text-to-speech"},{"id":"tts-1","kind":"embedding","max_input_tokens":512,"tool_call":true},
			{"id":"custom-native","native_endpoints":["/v1/responses"]}, {"id":23},null
		]}`, []ModelDetail{
			{ID: "auto/gpt-5", Name: "Agent", Kind: KindChat, Tools: new(false), Vision: new(false), Reasoning: new(false), Context: new(32000), Output: new(2048)},
			{ID: "openrouter/a", Name: "A", Tools: new(true), Vision: new(true), Reasoning: new(true), Context: new(64000), Output: new(512)},
			{ID: "custom", Name: "B", Tools: new(true), Vision: new(false), Reasoning: new(true), Context: new(100)},
			{ID: "deepseek-flash", Kind: KindChat, Tools: new(true), Vision: new(true), Context: new(131072), Output: new(8192), Reasoning: new(true), ReasoningLevels: []string{"low", "high", "max"}},
			{ID: "opaque"}, {ID: "whisper-test", Kind: KindTTS},
			{ID: "tts-1", Kind: KindEmbedding, Context: new(512)}, {ID: "custom-native", Kind: KindChat},
		}},
		{ProtocolGemini, "/v1beta/models", `{"models":[
			{"name":"models/tts-decoy","supportedGenerationMethods":["embedContent","countTokens"],"displayName":"Vector","inputTokenLimit":512,"outputTokenLimit":1},
			{"name":"models/whisper-other","supportedGenerationMethods":["generateContent"],"inputTokenLimit":5000,"outputTokenLimit":64,"thinking":true},
			{"name":"models/forced","kind":"tts","supportedGenerationMethods":["generateContent"]},
			{"name":"models/draw","supportedGenerationMethods":["generateImages"]}
		]}`, []ModelDetail{
			{ID: "tts-decoy", Name: "Vector", Kind: KindEmbedding, Context: new(512)},
			{ID: "whisper-other", Kind: KindChat, Context: new(5000), Output: new(64), Reasoning: new(true)},
			{ID: "forced", Kind: KindTTS},
		}},
		{ProtocolOllama, "/api/tags", `{"models":[
			{"name":"lab:8b","capabilities":["completion","tools","vision","thinking"],"details":{"context_length":8192}},
			{"model":"vec:latest","capabilities":["embedding"]}
		]}`, []ModelDetail{
			{ID: "lab:8b", Kind: KindChat, Tools: new(true), Vision: new(true), Reasoning: new(true), Context: new(8192)},
			{ID: "vec:latest", Kind: KindEmbedding},
		}},
		{ProtocolAnthropic, "/v1/models", `{"data":[{"id":"claude-test","display_name":"Sonnet","type":"model","capabilities":{"image_input":{"supported":true},"thinking":{"supported":false}},"max_input_tokens":200000,"max_tokens":8192}]}`, []ModelDetail{
			{ID: "claude-test", Name: "Sonnet", Kind: KindChat, Vision: new(true), Reasoning: new(false), Context: new(200000), Output: new(8192)},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.protocol, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != tc.path || r.Header.Get("X-Magpie-Drawers") != "" || r.Header.Get("X-OpenCode-Session") != "" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			s := runtimeStore(t, DefaultDocument(), nil)
			// Keep exact provider/catalog precedence independent of seed updates.
			s.modelsDev = newModelsDevCache(s.dir)
			s.modelsDev.index.Store(parseModelsDev([]byte(`{"deepseek":{"models":{"deepseek-flash":{
				"tool_call":true,"modalities":{"input":["text","image"]},"limit":{"context":131072,"output":8192}
			}}}}`)))
			got, err := s.DiscoverDetails(t.Context(), "magpie", tc.protocol, srv.URL, "", nil)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				a, _ := json.Marshal(got)
				b, _ := json.Marshal(tc.want)
				t.Fatalf("got %s, %v\nwant %s", a, err, b)
			}
		})
	}
}

func TestMagpieToolsDefaultIsBoundToTheGateway(t *testing.T) {
	const page = `{"data":[
		{"id":"auto/deepseek-v4.1-flash"},
		{"id":"auto/unknown"},
		{"id":"auto/disabled","tool_call":false,"supported_parameters":["tools"]},
		{"id":"auto/gpt-5","tools":false},
		{"id":"auto/embed","kind":"embedding"},
		{"id":"auto/art","kind":"image"},
		{"id":"auto/only","native_endpoints":["/v1/responses"]}
	]}`
	for _, tc := range []struct {
		protocol, base, preset string
		magpie                 bool
	}{
		{ProtocolCompatible, "http://127.0.0.1:3425/v1", "", true},
		{ProtocolOpenAI, "http://localhost:3425", "", true},
		{ProtocolCompatible, "http://[::1]:3425/v1/", "", true},
		{ProtocolCompatible, "https://gateway.invalid/custom", "magpie", true},
		{ProtocolCompatible, "https://localhost.other.invalid:3425/v1", "", false},
		{ProtocolCompatible, "http://127.0.0.1:3425/other", "", false},
		{ProtocolCompatible, "http://127.0.0.1:3426/v1", "", false},
		{ProtocolAnthropic, "http://127.0.0.1:3425/v1", "", false},
		{ProtocolCompatible, "http://127.0.0.1:3425/v1", "openrouter", false},
	} {
		p, err := modelProvider(tc.protocol, tc.base, tc.preset)
		if err != nil {
			t.Fatal(err)
		}
		p.ID = "magpie"
		items, _, err := parseCatalog(p, []byte(page), nil)
		if err != nil || len(items) != 6 {
			t.Fatalf("%+v: catalog %+v %v", tc, items, err)
		}
		for _, item := range items[:2] {
			wantTools := tc.magpie || item.ID == "auto/deepseek-v4.1-flash"
			if (wantTools && (item.Tools == nil || !*item.Tools)) || (!wantTools && item.Tools != nil) || item.Context != nil || item.Output != nil {
				t.Errorf("%+v: defaults for %+v", tc, item)
			}
		}
		for _, item := range items[2:4] {
			if item.Tools == nil || *item.Tools {
				t.Errorf("%+v: explicit false lost for %s", tc, item.ID)
			}
		}
		if items[4].ID != "auto/embed" || items[4].Tools != nil || (items[5].Route == "openai-responses") != tc.magpie {
			t.Errorf("%+v: wrong kind or route %+v", tc, items[4:])
		}
	}
}

func TestRecognitionServicesAreNotImportable(t *testing.T) {
	for _, id := range []string{"whisper-1", "gpt-4o-mini-transcribe", "speech_to_text", "vendor/ASR.v2"} {
		if _, ok := modelDetail(app.Provider{}, id, nil, nil); ok {
			t.Errorf("offered recognition model %q", id)
		}
	}
	for _, metadata := range []modelFields{
		{"name": "Whisper Large"}, {"kind": "asr"},
		{"native_endpoints": []any{"/v1/audio/transcriptions"}},
		{"input_modalities": []any{"audio"}, "output_modalities": []any{"text"}},
	} {
		if _, ok := modelDetail(app.Provider{}, "opaque", metadata, nil); ok {
			t.Errorf("offered recognition service %+v", metadata)
		}
	}
}

func TestKnownAndBoundedModelHints(t *testing.T) {
	want := []ModelDetail{
		{ID: "openai/gpt-4o-mini", Kind: KindChat, Tools: new(true), Vision: new(true), Context: new(128000), Output: new(16384)},
		{ID: "auto/gpt-6.3-astra", Kind: KindChat},
		{ID: "auto/deepseek-v4.1-flash", Kind: KindChat, Tools: new(true)},
		{ID: "qwen3-vl-thinking:8b", Kind: KindChat, Vision: new(true), Reasoning: new(true), Tools: new(true)},
		{ID: "deepseek-reasoner", Kind: KindChat, Reasoning: new(true), Tools: new(true)},
		{ID: "vendor/text-embedding-3-large", Kind: KindEmbedding},
		{ID: "nomic-embed-text:latest", Kind: KindEmbedding},
		{ID: "Baai/bge-m3", Kind: KindEmbedding},
		{ID: "gpt-4o-mini-tts", Kind: KindTTS}, {ID: "text-to-speech", Kind: KindTTS},
		{ID: "embedding/watts"}, {ID: "unembedded"}, {ID: "nasri"}, {ID: "revision"}, {ID: "chatty"},
	}
	for _, w := range want {
		got, ok := modelDetail(app.Provider{}, w.ID, modelFields{"name": w.Name}, nil)
		if !ok || !reflect.DeepEqual(got, w) {
			t.Errorf("%s: %+v, want %+v", w.ID, got, w)
		}
	}
	data, err := json.Marshal(ModelDetail{ID: "x", Tools: new(false)})
	if err != nil || string(data) != `{"id":"x","tools":false}` {
		t.Fatalf("explicit false or absent fields lost: %s %v", data, err)
	}
}
