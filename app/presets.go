package app

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/providerhttp"
)

// BuiltinProviders returns independent templates. No credentials, network
// requests, enabled models or persistent records are created here.
func BuiltinProviders() []Provider {
	providers := make([]Provider, 0, len(providerAdapters))
	for _, a := range providerAdapters {
		providers = append(providers, a.Descriptor().Provider)
	}
	return providers
}

// BuiltinProvider returns a template with a stable default connection ID.
// For a second account, change ID and Name and keep Preset.
func BuiltinProvider(id string) (Provider, error) {
	for _, a := range providerAdapters {
		p := a.Descriptor().Provider
		if p.ID == id {
			return p, nil
		}
	}
	return Provider{}, core.ErrNotFound
}

func (s modelsService) Providers(ctx context.Context) ([]Provider, error) {
	all, err := list[Provider](ctx, s.Engine, "providers")
	slices.SortFunc(all, func(a, b Provider) int { return strings.Compare(a.ID, b.ID) })
	return all, err
}

func (p Provider) magpie() bool {
	if p.Protocol != "openai-compatible" && p.Protocol != "openai-chat" && p.Protocol != "openai" && p.Protocol != "openai-chat-completions" {
		return false
	}
	// A connection ID is user-controlled. Only an explicit preset or the
	// local gateway address may opt a connection into Magpie discovery.
	if p.Preset != "" {
		return p.Preset == "magpie"
	}
	u, err := url.Parse(p.Endpoint)
	if err != nil || u.Port() != "3425" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "127.0.0.1", "::1", "localhost":
		path := strings.TrimRight(u.Path, "/")
		return path == "" || path == "/v1"
	}
	return false
}

// CatalogRoute returns the only wire override that a host needs to persist.
// Native endpoints describe protocol support and never supply an outbound URL.
func (p Provider) CatalogRoute(id string, native []string) string {
	if len(native) == 0 || !p.magpie() {
		return ""
	}
	var chat, responses bool
	for _, e := range native {
		path := strings.TrimRight(e, "/")
		chat = chat || strings.HasSuffix(path, "/chat/completions")
		responses = responses || strings.HasSuffix(path, "/responses")
	}
	name := strings.ToLower(id[strings.LastIndex(id, "/")+1:])
	if responses && (!chat || prefersResponses(name)) {
		return "openai-responses"
	}
	return ""
}

func (p Provider) route(id string, native []string) string {
	if wire := p.Adapter().Descriptor().WireProtocol; wire != "" {
		return wire
	}
	if route := p.CatalogRoute(id, native); route != "" {
		return route
	}
	if p.Protocol == "openai-compatible" {
		switch p.Preset {
		case "kimi-coding-plan":
			return "anthropic"
		case "opencode-go":
			name := strings.ToLower(id)
			switch {
			case strings.HasPrefix(name, "claude-"), strings.HasPrefix(name, "minimax-"), strings.HasPrefix(name, "qwen"):
				return "anthropic"
			case strings.HasPrefix(name, "gemini-"):
				return "gemini"
			case strings.HasPrefix(name, "gpt-"), strings.HasPrefix(name, "muse-spark"), strings.HasPrefix(name, "grok-"):
				return "openai-responses"
			}
		}
	}
	return p.Protocol
}

func prefersResponses(name string) bool {
	switch {
	case strings.HasPrefix(name, "gpt-oss"):
		return false
	case strings.HasPrefix(name, "gpt-"), strings.HasPrefix(name, "chatgpt-"), strings.HasPrefix(name, "chat-latest"), strings.HasPrefix(name, "codex-"):
		return true
	default:
		return len(name) > 1 && name[0] == 'o' && name[1] >= '0' && name[1] <= '9'
	}
}

// AcceptsModelRoute checks a saved protocol hint against the connection
// that supplied it. An empty hint always uses the provider's normal routing.
func (p Provider) AcceptsModelRoute(route string) bool {
	return route == "" || route == "openai-responses" && p.magpie()
}

// ReasoningLevels returns the model's advertised levels that the actual
// protocol adapter can encode. Never infer a set from the model name.
func (p Provider) ReasoningLevels(id, route string, declared []string) []string {
	if !p.AcceptsModelRoute(route) {
		return nil
	}
	if route == "" {
		route = p.route(id, nil)
	}
	var levels []string
	seen := make(map[string]bool)
	for _, candidate := range declared {
		v := strings.TrimSpace(candidate)
		// Fold standard levels only. A gateway extension may be case-sensitive.
		switch lower := strings.ToLower(v); lower {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent":
			v = lower
		}
		if filter, ok := p.Adapter().(effortFilter); ok && !filter.supportsEffort(v) {
			continue
		}
		if !seen[v] && core.SupportsReasoningLevel(route, v) {
			seen[v] = true
			levels = append(levels, v)
		}
	}
	return levels
}

// NewProviderModel applies the same wire selection as Engine to a host-owned
// connection. The caller supplies the validated base URL and its bound key.
// A saved hint can only select Responses on a Magpie connection.
func NewProviderModel(cfg core.ModelConfig, preset, route string) (core.LanguageModel, error) {
	if (Provider{Preset: preset}).Adapter().Descriptor().Auth != "" {
		return nil, fmt.Errorf("%w: subscription requires a signed-in account", core.ErrDenied)
	}
	// Require an explicit connection before changing wire protocols. An empty
	// endpoint would let Core substitute another provider's default origin.
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		strings.ContainsAny(cfg.Endpoint, "?#\\") || strings.TrimSpace(cfg.RemoteID) == "" || cfg.ContextWindow < 0 || cfg.MaxOutputTokens < 0 {
		return nil, fmt.Errorf("%w: provider model configuration", core.ErrInvalid)
	}
	if cfg.CredentialRef != "" && cfg.APIKey == "" {
		return nil, fmt.Errorf("%w: unresolved credential", core.ErrDenied)
	}
	if preset != "" {
		template, err := BuiltinProvider(preset)
		if err != nil || cfg.Protocol != template.Protocol {
			return nil, fmt.Errorf("%w: incompatible preset", core.ErrInvalid)
		}
	}
	p := Provider{ID: cfg.ProviderID, Protocol: cfg.Protocol, Endpoint: cfg.Endpoint, Preset: preset}
	if cfg.Protocol == "openai-responses" || !p.AcceptsModelRoute(route) {
		return nil, fmt.Errorf("%w: incompatible model route", core.ErrInvalid)
	}
	cfg.Protocol = p.route(cfg.RemoteID, nil)
	if route != "" {
		cfg.Protocol = route
	}
	return p.Adapter().NewModel(cfg, nil)
}

func (a apiAdapter) NewModel(cfg core.ModelConfig, _ CredentialProvider) (core.LanguageModel, error) {
	p := a.template
	p.Endpoint = cfg.Endpoint
	if p.Protocol == "" {
		p.Protocol = cfg.Protocol
	}
	if cfg.CredentialRef != "" && cfg.APIKey == "" {
		return nil, core.ErrDenied
	}
	if cfg.HTTPClient == nil {
		cfg.DefaultHTTPTimeout = true
	}
	cfg.HTTPClient = p.ModelHTTPClient(cfg.HTTPClient)
	// Only the official OpenAI preset can infer a Responses endpoint
	// from a reasoning capability. A custom gateway retains its own route.
	if p.Preset == "openai" && cfg.Protocol == "openai" && (cfg.ReasoningSummary || len(cfg.ReasoningLevels) > 0) &&
		strings.EqualFold(gatewayBase(cfg.Endpoint), "https://api.openai.com/v1") {
		cfg.Protocol = "openai-responses"
	}
	cfg.ChatMaxTokens = cfg.ChatMaxTokens || p.Preset == "deepseek"
	if cfg.Protocol == "openai-responses" {
		cfg.MaxOutputTokens = core.NormalizeMaxOutputTokens(cfg.ContextWindow, cfg.MaxOutputTokens)
		cfg.ReasoningLevels = slices.Clone(cfg.ReasoningLevels)
		return &responsesModel{cfg: cfg}, nil
	}
	return core.NewModel(cfg)
}

type sessionContextKey struct{}
type presetTransport struct {
	base     http.RoundTripper
	endpoint *url.URL
	magpie   bool
}

func (t presetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.endpoint == nil || req.URL.Scheme != t.endpoint.Scheme || !strings.EqualFold(req.URL.Host, t.endpoint.Host) ||
		(req.Host != "" && !strings.EqualFold(req.Host, t.endpoint.Host)) ||
		!strings.HasPrefix(req.URL.EscapedPath(), t.endpoint.EscapedPath()+"/") {
		return nil, core.ErrDenied
	}
	request := req.Clone(req.Context())
	if t.magpie {
		if req.Method == http.MethodGet && req.URL.EscapedPath() == t.endpoint.EscapedPath()+"/models" {
			request.Header.Set("X-Magpie-Drawers", "1")
		}
	} else {
		id, _ := req.Context().Value(sessionContextKey{}).(string)
		if id == "" {
			id = uid()
		}
		request.Header.Set("X-OpenCode-Session", digest([]byte(id)))
		request.Header.Set("User-Agent", "QuailHarness")
	}
	return t.base.RoundTrip(request)
}

// ModelHTTPClient copies the host's client, refuses redirects and confines
// preset headers to this provider. The supplied client remains reusable.
func (p Provider) ModelHTTPClient(base *http.Client) *http.Client {
	client := http.Client{Timeout: 2 * time.Minute}
	if base != nil {
		client = *base
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Transport = p.Adapter().Transport(p, providerhttp.Transport(client.Transport))
	return &client
}

func (apiAdapter) Transport(p Provider, base http.RoundTripper) http.RoundTripper {
	magpie := p.magpie()
	if magpie || p.Preset == "opencode-go" && p.Protocol == "openai-compatible" {
		// A bare OpenCode origin can use different default paths (e.g.
		// /v1beta for Gemini). Only Magpie fixes a default /v1 catalog.
		endpoint := strings.TrimRight(p.Endpoint, "/")
		if magpie {
			endpoint = gatewayBase(endpoint)
		}
		u, _ := url.Parse(endpoint)
		return presetTransport{base: base, endpoint: u, magpie: magpie}
	}
	return base
}

func (e *Engine) providerConfig(ctx context.Context, p Provider, remote string, vision bool) (core.ModelConfig, error) {
	cfg := core.ModelConfig{ProviderID: p.ID, Protocol: p.Protocol, Endpoint: p.Endpoint, RemoteID: remote, Vision: vision}
	if p.Adapter().Descriptor().Auth != "" && (p.CheckPreset() != nil || p.CredentialRef == "") {
		return cfg, core.ErrDenied
	}
	cfg.DefaultHTTPTimeout = e.cfg.HTTPClient == nil
	cfg.HTTPClient = e.cfg.HTTPClient
	if p.CredentialRef != "" && p.Protocol != "mock" {
		if e.cfg.Credentials == nil {
			return cfg, fmt.Errorf("%w: missing credential provider", core.ErrDenied)
		}
		key, err := e.cfg.Credentials.Credential(ctx, p.CredentialRef)
		if err != nil {
			return cfg, err
		}
		cfg.APIKey = strings.TrimSpace(key)
		if cfg.APIKey == "" {
			return cfg, fmt.Errorf("%w: empty credential", core.ErrDenied)
		}
	}
	return cfg, nil
}
