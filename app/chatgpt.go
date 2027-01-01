package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

const ChatGPTSubscription = "chatgpt-subscription"
const chatGPTResource = "https://api.openai.com/v1"

type chatGPTAdapter struct{}

func (chatGPTAdapter) Descriptor() ProviderDescriptor {
	return ProviderDescriptor{
		Provider: Provider{ID: ChatGPTSubscription, Preset: ChatGPTSubscription, Name: "ChatGPT Subscription", Protocol: "openai", Endpoint: chatGPTResource},
		Auth:     "siwc", After: "magpie", ModelIndex: "openai", WireProtocol: "openai-responses", ChatOnly: true,
		LoginLabel: "Continue with ChatGPT", LoginHint: "符合条件的请求将使用你的 ChatGPT 套餐额度，可在 ChatGPT 设置中管理。",
	}
}

// DecodeCatalog preserves the account's ordering and ignores hidden models.
func (a chatGPTAdapter) DecodeCatalog(body []byte) ([]CatalogModel, error) {
	var data struct{ Models []gatewayItem }
	if json.Unmarshal(body, &data) != nil || data.Models == nil {
		return nil, core.ErrInvalid
	}
	p := a.Descriptor().Provider
	models := make([]CatalogModel, 0, len(data.Models))
	seen := make(map[string]bool)
	for _, item := range data.Models {
		id := strings.TrimSpace(item.Slug)
		if item.Visibility != "list" || id == "" || seen[id] || len(id) > 200 || strings.ContainsAny(id, "\r\n\t\x00") {
			continue
		}
		seen[id] = true
		item.ID, item.Label = id, item.Display
		if item.Tools == nil {
			item.Tools = new(true)
		}
		model := item.model(p)
		model.ReasoningLevels = p.ReasoningLevels(id, "", model.ReasoningLevels)
		models = append(models, model)
	}
	return models, nil
}

func (chatGPTAdapter) Transport(_ Provider, base http.RoundTripper) http.RoundTripper {
	return subscriptionTransport{base: base}
}

func (chatGPTAdapter) supportsEffort(level string) bool {
	return slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}, level)
}

// NewModel binds Responses to a verified SIWC account.
// CredentialRef identifies the account, not its rotating access token. The
// host supplies a current subscription access token separately for each call.
func (a chatGPTAdapter) NewModel(cfg core.ModelConfig, credentials CredentialProvider) (core.LanguageModel, error) {
	if cfg.Protocol != "openai" || cfg.Endpoint != chatGPTResource || cfg.ProviderID == "" ||
		strings.TrimSpace(cfg.RemoteID) == "" || cfg.ContextWindow < 0 || cfg.MaxOutputTokens < 0 {
		return nil, core.ErrInvalid
	}
	if cfg.APIKey != "" || credentials == nil || cfg.CredentialRef == "" {
		return nil, core.ErrDenied
	}
	p := a.Descriptor().Provider
	cfg.DefaultHTTPTimeout = cfg.HTTPClient == nil
	cfg.HTTPClient = p.ModelHTTPClient(cfg.HTTPClient)
	cfg.Protocol = p.route(cfg.RemoteID, nil)
	cfg.ReasoningLevels = p.ReasoningLevels(cfg.RemoteID, "", cfg.ReasoningLevels)
	cfg.MaxOutputTokens = core.NormalizeMaxOutputTokens(cfg.ContextWindow, cfg.MaxOutputTokens)
	return &responsesModel{cfg: cfg, subscription: credentials}, nil
}

// Only the two SIWC resources can receive a plan access token. In particular
// a redirect, pagination cursor or an alternate OpenAI route cannot opt in.
type subscriptionTransport struct{ base http.RoundTripper }

func (t subscriptionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Host != "" && req.Host != req.URL.Host ||
		!(req.Method == http.MethodGet && req.URL.String() == chatGPTResource+"/models" ||
			req.Method == http.MethodPost && req.URL.String() == chatGPTResource+"/responses") {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, core.ErrDenied
	}
	r := req.Clone(req.Context())
	r.Header.Set("User-Agent", "QuailHarness")
	return t.base.RoundTrip(r)
}

const subscriptionNamespace = "quailharness"

// Subscription requests always stream and use a namespace for local tools.
// Output limits still participate in local budgeting but are not wire fields.
func (b *responseRequest) useSubscription() {
	b.Stream = true
	b.MaxOutputTokens = 0
	if len(b.Tools) != 0 {
		b.Tools = []responseTool{{Type: "namespace", Name: subscriptionNamespace,
			Description: "QuailHarness tools", Tools: b.Tools}}
	}
	for _, input := range b.Input {
		switch item := input.(type) {
		case map[string]any:
			if item["role"] == "system" {
				item["role"] = "developer"
			}
		case map[string]string:
			if item["type"] == "function_call" || item["type"] == "function_call_output" {
				item["namespace"] = subscriptionNamespace
			}
		}
	}
}

// Use the same safe categories for admission errors and response.failed events.
// Never include server messages, input parameters or unknown codes in receipts.
func subscriptionError(status int, data []byte) error {
	var event struct {
		Code     string
		Error    struct{ Code string }
		Response struct{ Error struct{ Code string } }
	}
	_ = json.Unmarshal(data, &event)
	for _, code := range []string{event.Response.Error.Code, event.Error.Code, event.Code} {
		switch code {
		case "subscription_sharing_usage_limit_exceeded", "subscription_sharing_user_not_eligible",
			"subscription_sharing_unsupported_capability", "subscription_sharing_route_not_supported",
			"subscription_sharing_invalid_user", "chatpass_v2_scope_not_authorized", "chatpass_v2_invalid_authorization_context":
			return errors.New("chatgpt: " + code)
		case "subscription_sharing_usage_unavailable", "subscription_sharing_user_unavailable":
			return errors.New("chatgpt: temporarily unavailable")
		}
	}
	if status >= 400 {
		return fmt.Errorf("gateway HTTP %d", status)
	}
	return errors.New("chatgpt: incomplete response")
}
