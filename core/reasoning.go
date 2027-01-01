package core

import (
	"regexp"
	"slices"
	"strings"
)

// Compatible gateways can declare their own effort IDs. Other protocols
// use fixed enums or translate the choice into a native switch.
var reasoningLevelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidReasoningLevel checks a level ID before a model or route is selected.
func ValidReasoningLevel(level string) bool {
	switch strings.ToLower(level) {
	case "default", "unknown", "invalid": // placeholders, not wire values
		return false
	}
	return reasoningLevelID.MatchString(level)
}

// SupportsReasoningLevel checks the wire format only. A model must also
// explicitly advertise the level, even when others on the same route use it.
func SupportsReasoningLevel(protocol, level string) bool {
	switch protocol {
	case "openai", "openai-chat", "openai-compatible", "openai-chat-completions", "openai-responses":
		return ValidReasoningLevel(level)
	case "anthropic", "anthropic-messages":
		return slices.Contains([]string{"none", "low", "medium", "high", "xhigh", "max"}, level)
	case "gemini", "google-gemini":
		return slices.Contains([]string{"minimal", "low", "medium", "high", "xhigh"}, level)
	case "ollama":
		return slices.Contains([]string{"none", "low", "medium", "high"}, level)
	}
	return false
}

func (c ModelConfig) SupportsReasoningEffort(level string) bool {
	return level == "" || SupportsReasoningLevel(c.Protocol, level) && slices.Contains(c.ReasoningLevels, level)
}

func (m *Model) SupportsReasoningEffort(level string) bool {
	return m != nil && m.cfg.SupportsReasoningEffort(level)
}

func (r Request) showReasoning() bool {
	return r.IncludeReasoningSummary && r.ReasoningEffort != "none"
}

func (m *Model) requestReasoning(r Request) bool {
	return r.showReasoning() && (m.cfg.ReasoningSummary || len(m.cfg.ReasoningLevels) > 0)
}

// Each adapter allowlists the visible field and keeps opaque protocol state
// separate. The same accumulator handles SSE, NDJSON and whole JSON replies.
type reasoningBuffer struct {
	show     bool
	kind     string
	text     strings.Builder
	progress func()
}

func (b *reasoningBuffer) add(emit func(Delta) error, index int, text string) error {
	if text == "" {
		return nil
	}
	if b.progress != nil {
		b.progress()
	}
	b.text.WriteString(text)
	if b.show && emit != nil {
		return emit(Delta{Kind: "reasoning_summary", ReasoningKind: b.kind, Index: index, Text: text})
	}
	return nil
}

func (b *reasoningBuffer) finish(r *Reply) {
	if b.show && b.text.Len() != 0 {
		r.ReasoningKind, r.ReasoningSummary = b.kind, b.text.String()
	}
}
