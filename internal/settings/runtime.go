package settings

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// Errors returned by model resolution. None of them wraps provider text or a
// credential, so a host can show them to the user as they are.
var (
	// ErrModelNotFound reports that no provider in the catalog holds this model ID.
	ErrModelNotFound = errors.New("settings: model not found")
	// ErrModelKind reports that the model is not a chat model.
	ErrModelKind = errors.New("settings: model is not a chat model")
	// ErrProviderDisabled reports that the provider holding the model is off.
	ErrProviderDisabled = errors.New("settings: provider disabled")
	// ErrModelDisabled reports that the model itself is off.
	ErrModelDisabled = errors.New("settings: model disabled")
	// ErrCredentialMissing reports that a hosted provider has no stored credential.
	ErrCredentialMissing = errors.New("settings: provider credential missing")
	// ErrProtocolUnsupported reports a protocol the runtime cannot call.
	ErrProtocolUnsupported = errors.New("settings: provider protocol unsupported")
	// ErrEndpoint reports a provider URL the runtime refuses to use.
	ErrEndpoint = errors.New("settings: provider endpoint rejected")
	// ErrNotConfigured reports that no default model is configured and the host
	// passed no explicit fallback.
	ErrNotConfigured = errors.New("settings: no default model configured")
)

// secretLookup reads the stored credential of one provider. The endpoint is
// part of the key, so a credential saved for one host is never sent to another.
type secretLookup func(id, protocol, url string) (string, error)

// secretFromStore adapts [Store.Secret] for the runtime helpers. A missing or
// failing store yields no credential rather than an error: model resolution
// reports the missing credential itself.
func secretFromStore(s *Store) secretLookup {
	return func(id, protocol, url string) (string, error) {
		if s == nil {
			return "", errors.New("settings: no store")
		}
		return s.Secret(id, protocol, url)
	}
}

// coreProtocol maps a protocol name persisted by the settings page (see
// `protocols` in src/lib/models.ts) to the name [core.NewModel] accepts.
func coreProtocol(protocol string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case ProtocolOpenAI, "openai-chat", "openai-chat-completions":
		return "openai", nil
	case ProtocolCompatible, "openai-compatible":
		return "openai-compatible", nil
	case ProtocolAnthropic, "anthropic-messages":
		return "anthropic", nil
	case ProtocolGemini, "google-gemini":
		return "gemini", nil
	case ProtocolOllama:
		return "ollama", nil
	}
	return "", fmt.Errorf("%w: %w", core.ErrUnsupported, ErrProtocolUnsupported)
}

// normalizeEndpoint validates a provider base URL for a network call and
// returns it without a trailing slash. It applies the same rule the store uses
// to accept a provider URL, so a saved provider and a runtime request never
// disagree: HTTPS is required, loopback HTTP is allowed, and embedded
// credentials, query strings and fragments are refused because they leak into
// logs, receipts and error text.
func normalizeEndpoint(raw string) (string, error) {
	endpoint, err := cleanProviderURL(raw)
	if err != nil {
		// The reason is this package's own wording about the URL shape, never
		// provider text or a credential.
		return "", fmt.Errorf("%w: %w: %w", core.ErrInvalid, ErrEndpoint, err)
	}
	return endpoint, nil
}

// needsCredential reports whether an endpoint can only be reached with a stored
// credential. Loopback servers and Ollama commonly run locally without one;
// every other endpoint is a hosted service, where a missing credential is
// reported instead of sending an unauthenticated request.
func needsCredential(protocol, endpoint string) bool {
	if protocol == "ollama" {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return true
	}
	return !loopbackHost(u.Hostname())
}

// findModel returns the provider and model entry with this ID. Model IDs are
// unique across the catalog (src/lib/models.ts enforces the same rule), so the
// first match is the only one.
func findModel(catalog Catalog, id string) (Provider, Model, bool) {
	for _, p := range catalog.Providers {
		for _, m := range p.Models {
			if m.ID == id {
				return p, m, true
			}
		}
	}
	return Provider{}, Model{}, false
}

// defaultModel returns the configured default chat model and its label. It is
// empty when nothing usable is configured, including when the stored default
// points at a provider or model that is switched off.
func defaultModel(snap Snapshot) (id string, label string) {
	cat := snap.Document.Catalog
	id = strings.TrimSpace(cat.DefaultModel)
	if id == "" {
		return "", ""
	}
	provider, model, ok := findModel(cat, id)
	if !ok || !provider.Enabled || !model.Enabled || model.Kind != KindChat {
		return "", ""
	}
	label = strings.TrimSpace(model.Name)
	if label == "" {
		label = strings.TrimSpace(model.Request)
	}
	return model.ID, label
}

// resolveModel builds one concrete core model from a settings snapshot. It never
// invents a demo model and never substitutes another model for the requested
// one.
func resolveModel(ctx context.Context, snap Snapshot, store *Store, id string) (core.LanguageModel, error) {
	return store.ResolveSnapshotModel(ctx, snap, id, secretFromStore(store))
}

// ResolveSnapshotModel builds only the supplied catalog entry. Callers must
// check the snapshot version again after credential resolution. Account tokens
// remain behind the store's existing identity-bound login callback.
func (store *Store) ResolveSnapshotModel(ctx context.Context, snap Snapshot, id string, lookup func(string, string, string) (string, error)) (core.LanguageModel, error) {
	return store.ResolveCheckedModel(ctx, snap, id, lookup, nil)
}

// ResolveCheckedModel preserves the concrete provider adapter. Check both
// credential access and the final HTTP handoff, including cached clients.
func (store *Store) ResolveCheckedModel(ctx context.Context, snap Snapshot, id string, lookup func(string, string, string) (string, error), check func() error) (core.LanguageModel, error) {
	if check != nil {
		if err := check(); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("%w: %w: empty model ID", core.ErrInvalid, ErrModelNotFound)
	}
	provider, model, ok := findModel(snap.Document.Catalog, id)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrModelNotFound, id)
	}
	if model.Kind != KindChat {
		return nil, fmt.Errorf("%w: %s is %s", ErrModelKind, id, model.Kind)
	}
	if !provider.Enabled {
		return nil, fmt.Errorf("%w: %s", ErrProviderDisabled, provider.ID)
	}
	if !model.Enabled {
		return nil, fmt.Errorf("%w: %s", ErrModelDisabled, id)
	}
	p, err := modelProvider(provider.Protocol, provider.URL, provider.Preset)
	if err != nil {
		return nil, err
	}
	cfg, err := modelConfig(provider, model, p.Protocol, p.Endpoint, lookup)
	if err != nil {
		return nil, err
	}
	if check != nil {
		cfg.HTTPClient = CheckedModelClient(check)
		cfg.DefaultHTTPTimeout = true
	}
	adapter := p.Adapter()
	if adapter.Descriptor().Auth != "" {
		if store == nil || !p.AcceptsModelRoute(model.Route) {
			return nil, core.ErrInvalid
		}
		store.mu.Lock()
		entry := store.entries[provider.ID]
		store.mu.Unlock()
		state := store.loginState(entry)
		if entry.Preset != p.Preset || !state.granted || state.access == "" || state.identity == "" {
			return nil, ErrSignIn
		}
		cfg.CredentialRef = accountRef(provider.ID, state)
		return adapter.NewModel(cfg, app.CredentialFunc(func(ctx context.Context, ref string) (string, error) {
			if check != nil {
				if err := check(); err != nil {
					return "", err
				}
			}
			return store.loginToken(ctx, provider.ID, p.Preset, ref)
		}))
	}
	return app.NewProviderModel(cfg, p.Preset, model.Route)
}

// modelConfig turns one catalog entry into a core model configuration. Vision,
// context and output limits travel with the model, so the returned client keeps
// images, context accounting and the streaming protocol of its provider.
func modelConfig(provider Provider, model Model, protocol, endpoint string, lookup secretLookup) (core.ModelConfig, error) {
	remote := strings.TrimSpace(model.Request)
	if remote == "" {
		return core.ModelConfig{}, fmt.Errorf("%w: model %s has no request name", core.ErrInvalid, model.ID)
	}
	credential := ""
	login := loginType(provider.Preset) != ""
	if !login && lookup != nil {
		if stored, err := lookup(provider.ID, provider.Protocol, endpoint); err == nil {
			credential = strings.TrimSpace(stored)
		}
	}
	if !login && credential == "" && needsCredential(protocol, endpoint) {
		return core.ModelConfig{}, fmt.Errorf("%w: %w: provider %s", core.ErrDenied, ErrCredentialMissing, provider.ID)
	}
	cfg := core.ModelConfig{
		ReasoningLevels:  model.ReasoningLevels,
		ReasoningSummary: model.Reasoning,
		ProviderID:       provider.ID,
		Protocol:         protocol,
		RemoteID:         remote,
		Endpoint:         modelBase(protocol, endpoint),
		APIKey:           credential,
		Vision:           model.Vision,
	}
	if model.Context != nil {
		cfg.ContextWindow = *model.Context
	}
	if model.Output != nil {
		cfg.MaxOutputTokens = *model.Output
	}
	return cfg, nil
}

// ResolveModel builds the model a host pinned to a session. It reads the saved
// catalog, so the answer matches what the settings page shows; a stale, disabled
// or non-chat entry is reported instead of falling back to another model.
func (s *Store) ResolveModel(ctx context.Context, id string) (core.LanguageModel, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: %w: no settings store", core.ErrInvalid, ErrModelNotFound)
	}
	return resolveModel(ctx, s.Snapshot(), s, id)
}

// Default returns the configured default chat model ID and its label. Both are
// empty when no usable default is configured.
func (s *Store) Default() (id string, label string) {
	if s == nil {
		return "", ""
	}
	return defaultModel(s.Snapshot())
}

// CurrentModel returns a model that re-reads the current default on every call,
// so a Bot picks up a settings change on its next turn without a restart. The
// returned value implements [core.StreamingModel]. A stream already running
// keeps the model it started with.
//
// fallback is used only when no default model is configured at all; it is the
// host's explicit choice, such as a model named by an environment variable. A
// configured default that is broken is reported as an error, never replaced by
// the fallback and never by a demo model.
func (s *Store) CurrentModel(fallback core.LanguageModel) core.LanguageModel {
	return &liveModel{store: s, fallback: fallback}
}

// liveModel resolves the default model for every call. It keeps the
// capabilities of whatever it resolves, including vision, context window and
// the streaming protocol.
type liveModel struct {
	store    *Store
	fallback core.LanguageModel
}

// current resolves the model for one call. A configured default and the
// fallback belong to two different claims: once a default exists, a broken
// default is an error and the fallback stays out of the way.
func (l *liveModel) current(ctx context.Context) (core.LanguageModel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if l.store != nil {
		snap := l.store.Snapshot()
		if id, _ := defaultModel(snap); id != "" {
			return resolveModel(ctx, snap, l.store, id)
		}
	}
	if l.fallback != nil {
		return l.fallback, nil
	}
	return nil, fmt.Errorf("%w: %w: default chat model", core.ErrInvalid, ErrNotConfigured)
}

func (l *liveModel) Generate(ctx context.Context, req core.Request) (core.Reply, error) {
	m, err := l.current(ctx)
	if err != nil {
		return core.Reply{}, err
	}
	if client, ok := m.(*core.Model); ok {
		return client.Generate(ctx, req)
	}
	return core.Generate(ctx, m, req)
}

// Stream keeps the provider stream of the resolved model. A provider that
// signed its turns (Gemini) still checks the signature owner inside core, so a
// continuation recorded by one provider is refused by another instead of being
// forwarded.
func (l *liveModel) Stream(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
	if emit == nil {
		return core.Reply{}, fmt.Errorf("%w: missing stream consumer", core.ErrInvalid)
	}
	m, err := l.current(ctx)
	if err != nil {
		return core.Reply{}, err
	}
	if client, ok := m.(*core.Model); ok {
		return client.Stream(ctx, req, emit)
	}
	return core.Stream(ctx, m, req, emit)
}

// resolved reports the model the next call would use, for the capability
// accessors core asks about before a turn starts.
func (l *liveModel) resolved() core.LanguageModel {
	m, err := l.current(context.Background())
	if err != nil {
		return nil
	}
	return m
}

func (l *liveModel) SupportsVision() bool {
	if m, ok := l.resolved().(interface{ SupportsVision() bool }); ok {
		return m.SupportsVision()
	}
	return false
}

func (l *liveModel) ContextWindow() int {
	if m, ok := l.resolved().(interface{ ContextWindow() int }); ok {
		return m.ContextWindow()
	}
	return 0
}

func (l *liveModel) MaxOutputTokens() int {
	if m, ok := l.resolved().(interface{ MaxOutputTokens() int }); ok {
		return m.MaxOutputTokens()
	}
	return 0
}

// ProtocolIdentity keys the context measurements of one connection. An
// unresolved model keeps its own key so measurements of two failures never mix.
func (l *liveModel) ProtocolIdentity() string {
	if m, ok := l.resolved().(interface{ ProtocolIdentity() string }); ok {
		if id := m.ProtocolIdentity(); id != "" {
			return id
		}
	}
	return "settings:unresolved"
}

func (l *liveModel) RemoteID() string {
	if m, ok := l.resolved().(interface{ RemoteID() string }); ok {
		return m.RemoteID()
	}
	return ""
}
