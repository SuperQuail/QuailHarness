package settings

import (
	"cmp"
	"strings"

	"github.com/superquail/quailharness/app"
)

// ModelDetail describes an import candidate. ID is always the request ID.
// Omitted flags and limits are unknown, including on an otherwise known model.
type ModelDetail struct {
	ReasoningLevels []string `json:"reasoningLevels,omitempty"`
	ID              string   `json:"id"`
	Name            string   `json:"name,omitempty"`
	Kind            string   `json:"kind,omitempty"`
	Tools           *bool    `json:"tools,omitempty"`
	Vision          *bool    `json:"vision,omitempty"`
	Reasoning       *bool    `json:"reasoning,omitempty"`
	Context         *int     `json:"context,omitempty"`
	Output          *int     `json:"output,omitempty"`
	Route           string   `json:"route,omitempty"`
}

// Optional metadata is heterogeneous even within one compatible catalog.
// Read only known fields, so a malformed hint cannot discard the whole page.
type modelFields map[string]any

func (f modelFields) object(key string) modelFields {
	obj, _ := f[key].(map[string]any)
	return obj
}

func (f modelFields) list(key string) []string {
	items, _ := f[key].([]any)
	var out []string
	for _, item := range items {
		if s := catalogText(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (f modelFields) label(id string) string {
	for _, key := range []string{"magpie_label", "name", "display_name", "displayName", "label"} {
		s := catalogText(f[key])
		if s != "" && s != id && s != "models/"+id && len(s) <= maxNameLength && !hasControl(s) {
			return s
		}
	}
	return ""
}

func (f modelFields) flag(keys ...string) *bool {
	for _, source := range []modelFields{f, f.object("capabilities"), f.object("features")} {
		for _, key := range keys {
			v := source[key]
			if obj, ok := v.(map[string]any); ok {
				v = obj["supported"]
			}
			if b, ok := v.(bool); ok {
				return &b
			}
		}
	}
	return nil
}

func (f modelFields) tokens(keys ...string) *int {
	for _, source := range []modelFields{f, f.object("limit"), f.object("limits"), f.object("top_provider"), f.object("details")} {
		for _, key := range keys {
			if n, ok := source[key].(float64); ok && n > 0 && n <= maxTokenLimit && float64(int(n)) == n {
				return new(int(n))
			}
		}
	}
	return nil
}

func hasAny(values []string, names ...string) bool {
	for _, s := range values {
		for _, name := range names {
			if strings.EqualFold(s, name) {
				return true
			}
		}
	}
	return false
}

func (f modelFields) modalities(direction string) []string {
	for _, source := range []modelFields{f, f.object("architecture")} {
		if values := source.list(direction + "_modalities"); len(values) > 0 {
			return values
		}
		if values := source.object("modalities").list(direction); len(values) > 0 {
			return values
		}
	}
	// OpenRouter also describes the same modalities as text+image->text.
	in, out, ok := strings.Cut(catalogText(f.object("architecture")["modality"]), "->")
	if !ok {
		return nil
	}
	if direction == "output" {
		return strings.FieldsFunc(out, modalitySeparator)
	}
	return strings.FieldsFunc(in, modalitySeparator)
}

func modalitySeparator(r rune) bool { return r == '+' || r == ' ' }

func (f modelFields) reasoningLevels() []string {
	var values []string
	for _, key := range []string{"supported_reasoning_levels", "reasoning_levels", "reasoningLevels"} {
		levels, _ := f[key].([]any)
		for _, level := range levels {
			if obj, ok := level.(map[string]any); ok {
				level = obj["effort"]
			}
			if v := catalogText(level); v != "" {
				values = append(values, v)
			}
		}
		if len(values) > 0 {
			return values
		}
	}
	if levels := f.object("effort").list("supported_levels"); len(levels) != 0 {
		return levels
	}
	return f.object("thinking").list("values")
}

// imageKind is a filter result only. Image output is independent of the
// ability to understand a user's image, and a second chat record may share ID.
const imageKind = "image"

// Recognition services are configured by adapter, never imported as models.
const recognitionKind = "asr"

func explicitKind(f modelFields) string {
	for _, key := range []string{"kind", "type", "task", "mode", "model_type", "pipeline_tag", "purpose"} {
		value := strings.ReplaceAll(strings.ToLower(catalogText(f[key])), "_", "-")
		switch value {
		case "chat", "llm", "conversation", "conversational", "chat-completion", "chat-completions", "text-generation", "completion", "responses":
			return KindChat
		case "embedding", "embeddings", "embed", "text-embedding", "feature-extraction":
			return KindEmbedding
		case "asr", "stt", "speech-to-text", "automatic-speech-recognition", "transcription", "transcribe", "audio-transcription":
			return recognitionKind
		case "tts", "speech", "text-to-speech", "speech-synthesis", "audio-speech":
			return KindTTS
		case "image", "images", "drawing", "image-generation", "text-to-image", "image-to-image":
			return imageKind
		}
	}
	return ""
}

func providerKind(f modelFields, native, caps, inputs, outputs []string) string {
	if hasAny(outputs, "image") && !hasAny(outputs, "text") {
		return imageKind
	}
	if hasAny(outputs, "embedding", "embeddings") {
		return KindEmbedding
	}
	if hasAny(outputs, "audio") && !hasAny(outputs, "text") && hasAny(inputs, "text") {
		return KindTTS
	}
	if hasAny(inputs, "audio") && !hasAny(inputs, "text") && hasAny(outputs, "text") {
		return recognitionKind
	}
	methods := f.list("supportedGenerationMethods")
	if hasAny(methods, "embedContent", "batchEmbedContents", "embedText") || hasAny(caps, "embedding", "embeddings") {
		return KindEmbedding
	}
	if hasAny(methods, "generateContent", "streamGenerateContent", "generateMessage", "generateText") || hasAny(caps, "completion", "chat") {
		return KindChat
	}
	if hasAny(methods, "generateImage", "generateImages") {
		return imageKind
	}
	var kind string
	for _, endpoint := range native {
		path := strings.TrimRight(endpoint, "/")
		switch {
		case strings.HasSuffix(path, "/chat/completions"), strings.HasSuffix(path, "/responses"), strings.HasSuffix(path, "/messages"):
			return KindChat
		case strings.HasSuffix(path, "/embeddings"):
			kind = KindEmbedding
		case strings.HasSuffix(path, "/audio/transcriptions"):
			kind = recognitionKind
		case strings.HasSuffix(path, "/audio/speech"):
			kind = KindTTS
		case strings.HasSuffix(path, "/images/generations"), strings.HasSuffix(path, "/images/edits"):
			kind = imageKind
		}
	}
	return kind
}

func modelDetail(p app.Provider, id string, f modelFields, index *modelIndex) (ModelDetail, bool) {
	d := ModelDetail{ID: id, Name: f.label(id)}
	native, caps := f.list("native_endpoints"), f.list("capabilities")
	inputs, outputs := f.modalities("input"), f.modalities("output")
	hints := modelNameHints(id, d.Name)
	d.Kind = cmp.Or(explicitKind(f), providerKind(f, native, caps, inputs, outputs), hints.Kind)
	switch d.Kind {
	case imageKind, recognitionKind:
		return ModelDetail{}, false
	case KindTTS:
		return d, true
	}
	d.Context = f.tokens("context", "context_window", "context_length", "max_input_tokens", "max_context_length", "max_context_tokens", "contextWindow", "inputTokenLimit", "input")
	if d.Kind == KindEmbedding {
		return d, true
	}
	d.Output = f.tokens("output", "max_output_tokens", "max_completion_tokens", "max_tokens", "maxOutputTokens", "outputTokenLimit")
	// Provider facts outrank public data and offline defaults, field by field.
	// Never replace an explicit false or let an inferred limit invalidate a
	// reported one. Numeric limits are not inferred from a loose family match.
	catalog := index.lookup(p, id)
	if window := cmp.Or(catalog.Context, hints.Context); d.Context == nil && window != nil && (d.Output == nil || *d.Output <= *window) {
		d.Context = cloneInt(window)
	}
	d.Output = cloneInt(cmp.Or(d.Output, catalog.Output, hints.Output))
	if d.Output != nil && d.Context != nil && *d.Output > *d.Context {
		d.Output = nil
	}
	d.Route = p.CatalogRoute(id, native)
	d.Tools = f.flag("tools", "tool_call", "tool_calling", "function_calling", "supports_tools", "supports_tool_calls", "supports_tool_calling", "supports_function_calling", "supportsTools", "toolCalling", "functionCalling", "supportsToolCalling", "supportsFunctionCalling")
	d.Vision = f.flag("vision", "image_input", "supports_vision", "supports_image_input", "supportsVision")
	d.Reasoning = f.flag("reasoning", "thinking", "supports_reasoning", "supports_thinking", "supportsReasoning")
	params := f.list("supported_parameters")
	if d.Tools == nil && (hasAny(params, "tools", "tool_choice", "functions", "function_call") || hasAny(caps, "tools", "tool_call", "tool_calling", "function_calling")) {
		d.Tools = new(true)
	}
	if d.Vision == nil {
		if len(inputs) > 0 {
			d.Vision = new(hasAny(inputs, "image", "vision"))
		} else if hasAny(caps, "vision", "image_input") {
			d.Vision = new(true)
		}
	}
	declared := f.reasoningLevels()
	if d.Reasoning == nil && (len(declared) > 0 || hasAny(params, "reasoning", "reasoning_effort", "include_reasoning") || hasAny(caps, "reasoning", "thinking")) {
		d.Reasoning = new(true)
	}
	// An explicit refusal, including one from the catalog, wins over a
	// gateway default. Never hand callers mutable pointers into the index.
	d.Tools = p.CatalogTools(cmp.Or(d.Tools, catalog.Tools, hints.Tools), nil)
	d.Vision = cmp.Or(d.Vision, catalog.Vision, hints.Vision)
	d.Reasoning = cmp.Or(d.Reasoning, catalog.Reasoning, hints.Reasoning)
	if d.Reasoning != nil && *d.Reasoning {
		if len(declared) == 0 {
			declared = catalog.ReasoningLevels
		}
		d.ReasoningLevels = p.ReasoningLevels(id, d.Route, declared)
	}
	for _, flag := range []**bool{&d.Tools, &d.Vision, &d.Reasoning} {
		if *flag != nil {
			*flag = new(**flag)
		}
	}
	return d, true
}
