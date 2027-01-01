package settings

import (
	"regexp"
	"strings"
	"unicode"
)

// Model names are the last resort. Match the request's leaf, never an
// organization or routing prefix. A display label can fill an unknown kind,
// but cannot assign a different model's numeric limits to an opaque alias.
func modelNameHints(id, label string) ModelDetail {
	name := strings.ToLower(id[strings.LastIndexByte(id, '/')+1:])
	h := nameHints(name)
	if label != "" && h.Kind == "" {
		display := nameHints(strings.ToLower(label))
		h.Kind = display.Kind
	}
	return h
}

// Offline defaults are confined to chat families with native tool support.
// Never infer a context size or reasoning levels from a family match.
var toolFamily = regexp.MustCompile(`^(deepseek[-_](flash|v[34]|r1-0528)|gpt-(4o|4\.[15]|4-turbo|5)|o[34]|claude-(3|4|opus|sonnet|haiku)|gemini-[23]|qwen-?(2\.5|[34]|plus|max|turbo|flash|coder)|kimi-(k2|k3|for-coding)|glm-[45]|minimax-m[12]|grok-[234]|llama-?([34]\.[1-9]|4))([._:/-]|$)`)

func nameHints(name string) ModelDetail {
	// Limits are for exact model IDs only. Dated releases, aliases, other
	// sizes and future versions may have different token budgets.
	switch name {
	case "gpt-4o", "gpt-4o-mini":
		return ModelDetail{Kind: KindChat, Tools: new(true), Vision: new(true), Context: new(128000), Output: new(16384)}
	case "gpt-4.1", "gpt-4.1-mini", "gpt-4.1-nano":
		return ModelDetail{Kind: KindChat, Tools: new(true), Vision: new(true), Context: new(1047576), Output: new(32768)}
	case "gpt-5", "gpt-5-mini", "gpt-5-nano":
		return ModelDetail{Kind: KindChat, Tools: new(true), Vision: new(true), Reasoning: new(true), Context: new(400000), Output: new(128000)}
	case "o3", "o4-mini":
		return ModelDetail{Kind: KindChat, Tools: new(true), Vision: new(true), Reasoning: new(true), Context: new(200000), Output: new(100000)}
	case "gemini-2.5-pro", "gemini-2.5-flash":
		return ModelDetail{Kind: KindChat, Tools: new(true), Vision: new(true), Reasoning: new(true), Context: new(1048576), Output: new(65536)}
	case "claude-3-5-sonnet-20241022":
		return ModelDetail{Kind: KindChat, Tools: new(true), Vision: new(true), Context: new(200000), Output: new(8192)}
	case "claude-3-7-sonnet-20250219", "claude-sonnet-4-20250514":
		return ModelDetail{Kind: KindChat, Tools: new(true), Vision: new(true), Reasoning: new(true), Context: new(200000), Output: new(64000)}
	case "deepseek-chat":
		return ModelDetail{Kind: KindChat, Tools: new(true)}
	case "deepseek-reasoner":
		return ModelDetail{Kind: KindChat, Reasoning: new(true), Tools: new(true)}
	}

	// Whole words avoid e.g. classifying "watts" as speech synthesis or
	// an organization named "embedding" as a vector model.
	words := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	joined := "-" + strings.Join(words, "-") + "-"
	switch {
	case hasAny(words, "embedding", "embeddings", "embed", "bge", "e5", "gte", "minilm"):
		return ModelDetail{Kind: KindEmbedding}
	case hasAny(words, "whisper", "asr", "stt", "transcription", "transcribe") || strings.Contains(joined, "-speech-to-text-"):
		return ModelDetail{Kind: recognitionKind}
	case hasAny(words, "tts", "kokoro") || strings.Contains(joined, "-text-to-speech-"):
		return ModelDetail{Kind: KindTTS}
	case hasAny(words, "imagen", "dalle") || strings.Contains(joined, "-dall-e-") || strings.Contains(joined, "-gpt-image-") ||
		strings.Contains(joined, "-text-to-image-") || strings.Contains(joined, "-stable-diffusion-"):
		return ModelDetail{Kind: imageKind}
	}

	var h ModelDetail
	if hasAny(words, "chat", "instruct", "gpt", "chatgpt", "claude", "gemini", "qwen", "qwen2", "qwen3", "llama", "llama3", "deepseek", "kimi", "minimax", "codex", "o1", "o3", "o4") {
		h.Kind = KindChat
	}
	if toolFamily.MatchString(name) && !hasAny(words, "base", "distill", "rerank", "reranker", "math", "audio", "realtime", "ocr", "guard", "image", "video", "moderation", "translate", "mt") {
		h.Kind = KindChat
		h.Tools = new(true)
	}
	if hasAny(words, "tools") || strings.Contains(joined, "-function-calling-") || strings.Contains(joined, "-tool-calling-") {
		h.Tools = new(true)
	}
	if hasAny(words, "vision", "vl", "llava") {
		h.Vision = new(true)
	}
	if hasAny(words, "thinking", "reasoning", "reasoner", "o1", "o3", "o4") || strings.Contains(joined, "-deepseek-r1-") {
		h.Reasoning = new(true)
	}
	return h
}
