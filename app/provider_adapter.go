package app

import (
	"net/http"

	"github.com/superquail/quailharness/core"
)

// ProviderDescriptor is trusted, immutable preset metadata. None of its
// capabilities can be granted by a stored connection ID or a display name.
type ProviderDescriptor struct {
	Provider
	Auth, LoginLabel, LoginHint, After string
	ModelIndex, WireProtocol           string
	ChatOnly                           bool
}

// ProviderAdapter owns the wire behavior of a connection. API key providers
// share one implementation. A hosted login can instead resolve a short-lived
// credential at dispatch time, even for long-running agents.
type ProviderAdapter interface {
	Descriptor() ProviderDescriptor
	NewModel(core.ModelConfig, CredentialProvider) (core.LanguageModel, error)
	Transport(Provider, http.RoundTripper) http.RoundTripper
}

// CatalogDecoder overrides protocol discovery for a nonstandard catalog.
// App and desktop import the same IDs, capabilities and ordering.
type CatalogDecoder interface {
	DecodeCatalog([]byte) ([]CatalogModel, error)
}

type effortFilter interface{ supportsEffort(string) bool }

type apiAdapter struct{ template Provider }

func apiPreset(id, name, protocol, endpoint string) apiAdapter {
	return apiAdapter{Provider{ID: id, Name: name, Protocol: protocol, Endpoint: endpoint, Preset: id}}
}

func (a apiAdapter) Descriptor() ProviderDescriptor { return ProviderDescriptor{Provider: a.template} }

// Registration order is also the order of unconfigured presets in settings.
var providerAdapters = []ProviderAdapter{
	apiPreset("magpie", "Magpie", "openai-compatible", "http://127.0.0.1:3425/v1"),
	chatGPTAdapter{},
	apiPreset("openai", "OpenAI", "openai", "https://api.openai.com/v1"),
	apiPreset("anthropic", "Anthropic", "anthropic", "https://api.anthropic.com/v1"),
	apiPreset("gemini", "Google Gemini", "gemini", "https://generativelanguage.googleapis.com/v1beta"),
	apiPreset("aihubmix", "AiHubMix", "openai-compatible", "https://api.inferera.com/v1"),
	apiPreset("deepseek", "DeepSeek", "openai-compatible", "https://api.deepseek.com/v1"),
	apiPreset("moonshot", "Moonshot", "openai-compatible", "https://api.moonshot.cn/v1"),
	apiPreset("zai-coding-plan", "Z.AI Coding Plan", "openai-compatible", "https://api.z.ai/api/coding/paas/v4"),
	apiPreset("kimi-coding-plan", "Kimi Coding Plan", "openai-compatible", "https://api.kimi.com/coding/v1"),
	apiPreset("opencode-go", "OpenCode Go", "openai-compatible", "https://opencode.ai/inference/go/v1"),
	apiPreset("openrouter", "OpenRouter", "openai-compatible", "https://openrouter.ai/api/v1"),
	apiPreset("azure", "Azure OpenAI", "openai-compatible", ""),
	apiPreset("volcengine", "Volcengine", "openai-compatible", "https://ark.cn-beijing.volces.com/api/v3"),
	apiPreset("ollama", "Ollama", "ollama", "http://127.0.0.1:11434/api"),
	apiPreset("cloudflare-ai-gateway", "Cloudflare AI Gateway", "openai-compatible", ""),
}

func (p Provider) Adapter() ProviderAdapter {
	if p.Preset != "" {
		for _, a := range providerAdapters {
			if a.Descriptor().ID == p.Preset {
				return a
			}
		}
	}
	// A custom connection has no registered metadata. Retain its original
	// protocol for transport selection even if the model uses a wire override.
	return apiAdapter{template: Provider{Protocol: p.Protocol}}
}

func (p Provider) storesCatalog() bool {
	_, custom := p.Adapter().(CatalogDecoder)
	return custom || p.magpie() || p.Preset == "deepseek"
}

// Login providers have a fixed issuer and resource. Do not let a user edit
// the target while retaining the connection's login semantics.
func (p Provider) CheckPreset() error {
	if p.Preset == "" {
		return nil
	}
	d := p.Adapter().Descriptor()
	if d.ID != p.Preset || d.Protocol != p.Protocol || d.Auth != "" && d.Endpoint != p.Endpoint {
		return core.ErrInvalid
	}
	return nil
}
