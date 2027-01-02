package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/providerhttp"
)

// CatalogModel keeps display and routing hints separate from provider/model IDs.
type CatalogModel struct {
	core.ModelInfo
	Label, Protocol                                string
	ContextWindow, MaxOutputTokens                 int
	ReasoningLevels, ServiceTiers, NativeEndpoints []string
	ImageOutput                                    bool
}

// ModelCatalog is the last successful gateway discovery, not a selection.
type ModelCatalog struct {
	RefreshedAt time.Time
	Models      []CatalogModel
}

func (s modelsService) Catalog(ctx context.Context, id string) (ModelCatalog, error) {
	return read[ModelCatalog](ctx, s.Engine, "provider_catalogs", id)
}

// savedModel pins the selected wire format until a model is saved again.
type savedModel struct {
	ReasoningLevels []string `json:"reasoningLevels,omitempty"`
	ContextWindow   int
	MaxOutputTokens int
	core.ModelInfo
	Protocol   string
	Connection string
}

type gatewayItem struct {
	ID, Name, Kind, Version string
	Slug, Visibility        string
	Label                   string   `json:"magpie_label"`
	Display                 string   `json:"display_name"`
	DisplayName             string   `json:"displayName"`
	Native                  []string `json:"native_endpoints"`
	Context                 int      `json:"context_window"`
	Length                  int      `json:"context_length"`
	MaxInput                int      `json:"max_input_tokens"`
	MaxContext              int      `json:"max_context_length"`
	MaxOutput               int      `json:"max_output_tokens"`
	MaxCompletion           int      `json:"max_completion_tokens"`
	Reasoning               *bool
	SupportsReasoning       *bool             `json:"supports_reasoning"`
	Levels                  []json.RawMessage `json:"supported_reasoning_levels"`
	OtherLevels             []json.RawMessage `json:"reasoning_levels"`
	Effort                  struct {
		Levels []json.RawMessage `json:"supported_levels"`
	} `json:"effort"`
	Tiers      []json.RawMessage `json:"service_tiers"`
	Tools      *bool             `json:"tool_call"`
	Params     []string          `json:"supported_parameters"`
	Modalities struct{ Input, Output []string }
	Inputs     []string `json:"input_modalities"`
	Outputs    []string `json:"output_modalities"`
}

func gatewayValues(values []json.RawMessage, key string) []string {
	var out []string
	for _, v := range values {
		var str string
		if json.Unmarshal(v, &str) != nil {
			var obj map[string]json.RawMessage
			if json.Unmarshal(v, &obj) != nil {
				continue
			}
			if json.Unmarshal(obj[key], &str) != nil {
				continue
			}
		}
		if str = strings.TrimSpace(str); str != "" && !slices.Contains(out, str) {
			out = append(out, str)
		}
	}
	return out
}

func firstPositive(nums ...int) int {
	for _, n := range nums {
		if n > 0 {
			return n
		}
	}
	return 0
}

// CatalogTools preserves an explicit refusal even if a generic parameter list
// mentions tools. Magpie offers function tools by default.
func (p Provider) CatalogTools(explicit *bool, parameters []string) *bool {
	if explicit != nil {
		return explicit
	}
	if p.magpie() || slices.Contains(parameters, "tools") {
		return new(true)
	}
	return nil
}

func (item gatewayItem) model(p Provider) CatalogModel {
	id := strings.TrimSpace(item.ID)
	label := strings.TrimSpace(item.Label)
	if label == "" {
		label = id
		for _, name := range []string{item.Name, item.Display, item.DisplayName} {
			if v := strings.TrimSpace(name); v != "" && v != id {
				label = v
				break
			}
		}
	}
	levels := gatewayValues(item.Levels, "effort")
	if len(levels) == 0 {
		levels = gatewayValues(item.OtherLevels, "effort")
	}
	if len(levels) == 0 {
		levels = gatewayValues(item.Effort.Levels, "effort")
	}
	var caps []string
	if tools := p.CatalogTools(item.Tools, item.Params); tools != nil && *tools {
		caps = append(caps, "tools")
	}
	if slices.Contains(item.Modalities.Input, "image") || slices.Contains(item.Inputs, "image") {
		caps = append(caps, "vision")
	}
	reasoning := item.Reasoning
	if reasoning == nil {
		reasoning = item.SupportsReasoning
	}
	if reasoning != nil && !*reasoning {
		levels = nil
	} else if reasoning != nil || len(levels) > 0 {
		caps = append(caps, "reasoning")
	}
	return CatalogModel{
		ModelInfo: core.ModelInfo{ProviderID: p.ID, RemoteID: id, Version: item.Version, Capabilities: caps},
		Label:     label, Protocol: p.route(id, item.Native), NativeEndpoints: item.Native,
		ContextWindow:   firstPositive(item.Context, item.Length, item.MaxInput, item.MaxContext),
		MaxOutputTokens: firstPositive(item.MaxOutput, item.MaxCompletion),
		ReasoningLevels: levels, ServiceTiers: gatewayValues(item.Tiers, "id"),
		ImageOutput: slices.Contains(item.Modalities.Output, "image") || slices.Contains(item.Outputs, "image"),
	}
}

func gatewayBase(endpoint string) string {
	endpoint = strings.TrimSuffix(strings.TrimRight(endpoint, "/"), "/chat/completions")
	if u, err := url.Parse(endpoint); err == nil && u.Path == "" {
		endpoint += "/v1"
	}
	return endpoint
}

// gatewayJSON never follows redirects or includes response bodies in errors.
func gatewayJSON(ctx context.Context, cfg core.ModelConfig, path string, body any, out any) error {
	method := http.MethodGet
	var r io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return core.ErrInvalid
		}
		method, r = http.MethodPost, bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, gatewayBase(cfg.Endpoint)+path, r)
	if err != nil {
		return core.ErrInvalid
	}
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cfg.HTTPClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, providerhttp.ErrProxy) {
			return providerhttp.ErrProxy
		}
		return fmt.Errorf("gateway transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("gateway HTTP %d", resp.StatusCode)
	}
	const limit = 16 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return core.ErrLimit
	}
	if json.Unmarshal(data, out) != nil {
		return fmt.Errorf("%w: invalid gateway response", core.ErrInvalid)
	}
	return nil
}

func (s modelsService) discoverGateway(ctx context.Context, p Provider) ([]core.ModelInfo, error) {
	cfg, err := s.providerConfig(ctx, p, "probe", false)
	if err != nil {
		return nil, err
	}
	cfg.HTTPClient = p.ModelHTTPClient(cfg.HTTPClient)
	var body json.RawMessage
	if err := gatewayJSON(ctx, cfg, "/models", nil, &body); err != nil {
		return nil, err
	}
	if decoder, ok := p.Adapter().(CatalogDecoder); ok {
		models, err := decoder.DecodeCatalog(body)
		if err != nil {
			return nil, err
		}
		for i := range models {
			models[i].ProviderID = p.ID
			if cfg.APIKey != "" && (strings.Contains(models[i].RemoteID, cfg.APIKey) || strings.Contains(models[i].Label, cfg.APIKey)) {
				return nil, core.ErrInvalid
			}
		}
		return s.saveCatalog(ctx, p, models)
	}
	var data struct{ Data []gatewayItem }
	if json.Unmarshal(body, &data) != nil || data.Data == nil {
		return nil, fmt.Errorf("%w: missing model list", core.ErrInvalid)
	}
	models := make([]CatalogModel, 0, len(data.Data))
	seen := map[string]bool{}
	images := map[string]bool{}
	for _, item := range data.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			return nil, fmt.Errorf("%w: empty model ID", core.ErrInvalid)
		}
		if item.Kind == "image" {
			images[id] = true
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		models = append(models, item.model(p))
	}
	for i, m := range models {
		if images[m.RemoteID] {
			models[i].ImageOutput = true
		}
	}
	return s.saveCatalog(ctx, p, models)
}

func (s modelsService) saveCatalog(ctx context.Context, p Provider, models []CatalogModel) ([]core.ModelInfo, error) {
	catalog := ModelCatalog{RefreshedAt: time.Now().UTC(), Models: models}
	infos := make([]core.ModelInfo, len(models))
	for i, m := range models {
		infos[i] = m.ModelInfo
	}
	err := s.update(ctx, func(tx Transaction) error {
		current, err := get[Provider](tx, "providers", p.ID)
		if err != nil {
			return err
		}
		if current != p {
			return core.ErrConflict
		}
		return put(tx, "provider_catalogs", p.ID, catalog)
	})
	if err != nil {
		return nil, err
	}
	return infos, nil
}
