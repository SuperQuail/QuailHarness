package settings

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/superquail/quailharness/app"
)

// Only capability hints are used. In particular, catalog API addresses,
// headers, provider environment variables and prices never enter settings.
type devModel struct {
	Canonical  string `json:"canonical_model_id"`
	ToolCall   *bool  `json:"tool_call"`
	Reasoning  *bool  `json:"reasoning"`
	Modalities struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Limit struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
	Options []struct {
		Type   string   `json:"type"`
		Values []string `json:"values"`
	} `json:"reasoning_options"`
}

func (m devModel) detail() ModelDetail {
	d := ModelDetail{Tools: m.ToolCall, Reasoning: m.Reasoning}
	if len(m.Modalities.Input) != 0 {
		d.Vision = new(slices.ContainsFunc(m.Modalities.Input, func(s string) bool {
			return s == "image" || strings.HasPrefix(s, "image/")
		}))
	}
	if m.Limit.Context > 0 && m.Limit.Context <= maxTokenLimit {
		d.Context = new(m.Limit.Context)
	}
	if m.Limit.Output > 0 && m.Limit.Output <= maxTokenLimit && (d.Context == nil || m.Limit.Output <= *d.Context) {
		d.Output = new(m.Limit.Output)
	}
	for _, opt := range m.Options {
		if opt.Type == "effort" && len(opt.Values) > 0 && len(opt.Values) <= 32 {
			d.ReasoningLevels = opt.Values
			if d.Reasoning == nil {
				d.Reasoning = new(true)
			}
			break
		}
	}
	return d
}

// Exact provider records win. Bare aliases prefer the original publisher;
// unrelated gateways with the same ambiguous name must not win by map order.
type modelIndex struct {
	providers map[string]map[string]ModelDetail
	aliases   map[string]catalogAlias
}

type catalogAlias struct {
	detail ModelDetail
	rank   int
	owner  string
}

func (idx *modelIndex) alias(name, owner string, rank int, d ModelDetail) {
	if name == "" {
		return
	}
	prev := idx.aliases[name]
	if rank > prev.rank {
		idx.aliases[name] = catalogAlias{d, rank, owner}
	} else if rank == prev.rank && owner != prev.owner {
		idx.aliases[name] = catalogAlias{rank: rank}
	}
}

func parseModelsDev(data []byte) *modelIndex {
	var providers map[string]struct {
		Models map[string]json.RawMessage `json:"models"`
	}
	if json.Unmarshal(data, &providers) != nil {
		return nil
	}
	idx := &modelIndex{providers: make(map[string]map[string]ModelDetail), aliases: make(map[string]catalogAlias)}
	for provider, p := range providers {
		provider = strings.ToLower(provider)
		for key, raw := range p.Models {
			var m devModel
			if json.Unmarshal(raw, &m) != nil || key == "" || len(key) > maxNameLength || hasControl(key) {
				continue
			}
			if len(m.Modalities.Output) > 0 && !hasAny(m.Modalities.Output, "text") {
				continue
			}
			d := m.detail()
			if d.Tools == nil && d.Reasoning == nil && d.Vision == nil && d.Context == nil && d.Output == nil {
				continue
			}
			if idx.providers[provider] == nil {
				idx.providers[provider] = make(map[string]ModelDetail)
			}
			id := strings.ToLower(key)
			idx.providers[provider][id] = d
			canonical := strings.ToLower(m.Canonical)
			owner, _, _ := strings.Cut(canonical, "/")
			rank := 1
			if owner == provider || (canonical == "" && publisher(id) == provider) {
				rank = 2
			}
			idx.alias(id, provider, rank, d)
			if canonical != "" {
				idx.alias(canonical, provider, rank, d)
			}
		}
	}
	if len(idx.providers) == 0 {
		return nil
	}
	return idx
}

func publisher(id string) string {
	switch {
	case strings.HasPrefix(id, "gpt-"), strings.HasPrefix(id, "o3-"), strings.HasPrefix(id, "o4-"):
		return "openai"
	case strings.HasPrefix(id, "claude-"):
		return "anthropic"
	case strings.HasPrefix(id, "gemini-"):
		return "google"
	case strings.HasPrefix(id, "deepseek-"):
		return "deepseek"
	case strings.HasPrefix(id, "kimi-"):
		return "moonshotai"
	}
	return ""
}

func (idx *modelIndex) lookup(p app.Provider, request string) ModelDetail {
	if idx == nil {
		return ModelDetail{}
	}
	provider := p.Preset
	if override := p.Adapter().Descriptor().ModelIndex; override != "" {
		provider = override
	}
	switch provider {
	case "gemini":
		provider = "google"
	case "moonshot":
		provider = "moonshotai"
	case "":
		if p.Protocol == "openai" || p.Protocol == "anthropic" {
			provider = p.Protocol
		} else if p.Protocol == "gemini" {
			provider = "google"
		}
	}
	id := strings.ToLower(strings.TrimSpace(request))
	for {
		if d, ok := idx.providers[provider][id]; ok {
			return d
		}
		prefix, rest, qualified := strings.Cut(id, "/")
		if qualified {
			if d, ok := idx.providers[prefix][rest]; ok {
				return d
			}
		}
		if alias := idx.aliases[id]; alias.owner != "" {
			return alias.detail
		}
		if !qualified {
			return ModelDetail{}
		}
		id = rest
	}
}
