package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func TestBuiltinProviderTemplates(t *testing.T) {
	ctx := t.Context()
	e, err := app.Open(ctx, app.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	m := e.Models()
	if rows, err := m.Providers(ctx); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	presets := app.BuiltinProviders()
	seen := map[string]bool{}
	for _, p := range presets {
		if p.ID == "" || p.ID != p.Preset || p.Name == "" || p.CredentialRef != "" || seen[p.ID] {
			t.Fatal(p)
		}
		seen[p.ID] = true
		if p.Endpoint == "" {
			if _, err := m.SaveProvider(ctx, p); !errors.Is(err, core.ErrInvalid) {
				t.Fatal(p, err)
			}
			p.Endpoint = "https://example.invalid/v1"
		}
		if _, err := m.SaveProvider(ctx, p); err != nil {
			t.Fatal(p, err)
		}
	}
	if len(seen) != 16 || presets[0].ID != "magpie" || presets[1].ID != app.ChatGPTSubscription {
		t.Fatal(seen)
	}
	presets[0].Endpoint = "changed"
	p, err := app.BuiltinProvider("magpie")
	if err != nil || p.Endpoint != "http://127.0.0.1:3425/v1" {
		t.Fatal(p, err)
	}
	if _, err := app.BuiltinProvider("unknown"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if rows, err := m.Providers(ctx); err != nil || len(rows) != len(seen) {
		t.Fatal(rows, err)
	}
}

func TestMagpieCatalogRoutesAfterRestart(t *testing.T) {
	ctx := t.Context()
	var fail atomic.Bool
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("credential missing")
		}
		if r.URL.Path == "/v1/models" {
			if r.Method != "GET" || r.Header.Get("X-Magpie-Drawers") != "1" {
				t.Error("bad catalog request")
			}
			if fail.Load() {
				http.Error(w, "private upstream error", 502)
				return
			}
			io.WriteString(w, `{"data":[
                {"id":"draw","kind":"image"},
                {"id":"route","kind":"image"},
                {"id":"route","magpie_label":"本地路由","name":"raw","context_length":8000,"tool_call":true},
                {"id":"route","name":"ignored"},
                {"id":"provider/gpt-demo","native_endpoints":["/v1/responses/","/v1/chat/completions"],"display_name":"Dual","modalities":{"input":["text","image"]},"supported_reasoning_levels":[{"effort":"low"},"high"],"service_tiers":[{"id":"priority"}],"max_output_tokens":1024},
                {"id":"vendor/other","native_endpoints":["/v1/responses"]},
                {"id":"vendor/gpt-oss-1","native_endpoints":["/v1/responses","/v1/chat/completions"]}
            ]}`)
			return
		}
		if r.Method != "POST" || r.Header.Get("X-Magpie-Drawers") != "" {
			t.Error("leaked catalog header")
		}
		var body struct {
			Reasoning map[string]string
			Model     string
			Store     bool
			Input     []any
			Messages  []any
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests.Add(1)
		switch r.URL.Path {
		case "/v1/responses":
			if body.Reasoning["effort"] != "high" || body.Reasoning["summary"] != "auto" {
				t.Error("saved Magpie reasoning metadata lost", body.Reasoning)
			}
			if body.Model != "provider/gpt-demo" || len(body.Input) == 0 || body.Store {
				t.Error(body)
			}
			io.WriteString(w, `{"id":"resp1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"native"}]}],"usage":{"input_tokens":18,"input_tokens_details":{"cached_tokens":3},"output_tokens":2}}`)
		case "/v1/chat/completions":
			if body.Model != "route" || len(body.Messages) == 0 {
				t.Error(body)
			}
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"chat"},"finish_reason":"stop"}]}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	cfg := app.Config{DataDir: t.TempDir(), HTTPClient: srv.Client(), Credentials: app.CredentialFunc(func(_ context.Context, ref string) (string, error) {
		if ref != "vault-key" {
			return "", core.ErrDenied
		}
		return "test-key", nil
	})}
	open := func() *app.Engine {
		e, err := app.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.Close() })
		return e
	}
	e := open()
	m := e.Models()
	p, err := m.SaveProvider(ctx, app.Provider{Preset: "magpie", Endpoint: srv.URL, CredentialRef: "vault-key"})
	if err != nil {
		t.Fatal(err)
	}
	found, err := m.Discover(ctx, p.ID)
	if err != nil || len(found) != 4 {
		t.Fatal(found, err)
	}
	cat, err := m.Catalog(ctx, p.ID)
	if err != nil || len(cat.Models) != 4 || cat.RefreshedAt.IsZero() {
		t.Fatal(cat, err)
	}
	first, dual := cat.Models[0], cat.Models[1]
	if first.Label != "本地路由" || first.ContextWindow != 8000 || !first.ImageOutput || first.RemoteID != "route" || first.ID != "" || dual.Label != "Dual" || dual.MaxOutputTokens != 1024 || !slices.Contains(dual.Capabilities, "vision") || !slices.Equal(dual.ReasoningLevels, []string{"low", "high"}) || !slices.Equal(dual.ServiceTiers, []string{"priority"}) {
		t.Fatal(cat)
	}
	if dual.Protocol != "openai-responses" || cat.Models[2].Protocol != "openai-responses" || cat.Models[3].Protocol != "openai-compatible" {
		t.Fatal(cat)
	}
	fail.Store(true)
	if _, err = m.Discover(ctx, p.ID); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	for i, scope := range []string{"chat", "native"} {
		model, err := m.Save(ctx, found[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err = m.Bind(ctx, app.Binding{Scope: scope, Purpose: "chat", ModelID: model.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	cached, err := e.Models().Catalog(ctx, p.ID)
	if err != nil || !cached.RefreshedAt.Equal(cat.RefreshedAt) || len(cached.Models) != 4 {
		t.Fatal(cached, err)
	}
	for _, scope := range []string{"chat", "native"} {
		cfg := app.SessionConfig{Scope: scope}
		if scope == "native" {
			cfg.ReasoningEffort = "high"
		}
		s, err := e.Sessions().Create(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			r, err := s.Chat(ctx, "hello", app.Key("ask-"+scope))
			if err != nil || r.Text != scope || r.State != "Succeeded" {
				t.Fatal(r, err)
			}
		}
	}
	if requests.Load() != 2 {
		t.Fatal(requests.Load())
	}
	// The saved route must use its 8k window even after a reopen and failed refresh.
	session, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	if first, err := session.Chat(ctx, strings.Repeat("长", 6900)); err != nil || first.State != "Succeeded" || first.Compaction != nil {
		t.Fatal(first.State, first.Reason, err)
	}
	follow, err := session.Chat(ctx, "continue")
	if err != nil || follow.State != "Succeeded" || follow.Compaction == nil || follow.Usage.Calls < 2 {
		t.Fatal(follow, err)
	}
	head, err := e.Context().Summary(ctx, session.ID)
	if err != nil || head.Summary != "chat" || head.Point != *follow.Compaction {
		t.Fatal(head, err)
	}
	p.Endpoint += "/other"
	if _, err = e.Models().SaveProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Models().Catalog(ctx, p.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestPresetTransportIsBoundToProvider(t *testing.T) {
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	defer other.Close()
	for _, preset := range []string{"magpie", "opencode-go"} {
		p, err := app.BuiltinProvider(preset)
		if err != nil {
			t.Fatal(err)
		}
		p.Endpoint = other.URL + "/tenant-a/v1"
		client := p.ModelHTTPClient(nil)
		for _, endpoint := range []string{other.URL + "/tenant-b/v1/models", other.URL + "/tenant-a/v10/models"} {
			if _, err := client.Get(endpoint); !errors.Is(err, core.ErrDenied) {
				t.Fatalf("%s accepted foreign base path: %v", preset, err)
			}
		}
		p.Endpoint = "https://provider.invalid/tenant-a/v1"
		if _, err := p.ModelHTTPClient(nil).Get(other.URL + "/tenant-a/v1/models"); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("%s accepted foreign origin: %v", preset, err)
		}
	}
	if reached.Load() != 0 {
		t.Fatal("contacted an unrelated service")
	}
}

func TestMagpieNoSecretOrRedirect(t *testing.T) {
	ctx := t.Context()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected auth")
		}
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("X-Magpie-Drawers") != "1" {
				t.Error("missing gateway header")
			}
			http.Redirect(w, r, "/unexpected", 302)
		case "/normal/models":
			if r.Header.Get("X-Magpie-Drawers") != "" {
				t.Error("special header sent to another provider")
			}
			fmt.Fprint(w, `{"data":[{"id":"ordinary"}]}`)
		default:
			t.Error("unexpected redirect", r.URL.Path)
		}
	}))
	defer srv.Close()
	e, err := app.Open(ctx, app.Config{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	m := e.Models()
	p, err := m.SaveProvider(ctx, app.Provider{Preset: "magpie", Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Discover(ctx, p.ID); err == nil {
		t.Fatal("redirect accepted")
	}
	p, err = m.SaveProvider(ctx, app.Provider{Preset: "openrouter", Endpoint: srv.URL + "/normal"})
	if err != nil {
		t.Fatal(err)
	}
	if xs, err := m.Discover(ctx, p.ID); err != nil || len(xs) != 1 {
		t.Fatal(xs, err)
	}
}
