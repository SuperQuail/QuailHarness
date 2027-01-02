package app

import (
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

// RequestPrefixReport compares admitted ordinary requests within one task.
// LocalOnly excludes private replay, signed continuations and wire formatting.
// Actual input, cache reads and cost belong to UsageRecord ("usage/" + TurnID).
// context.compacted measures history and context.turn_compacted measures full requests.
type RequestPrefixReport struct {
	InstructionsHash, ToolsHash                string
	Messages, PreviousMessages, CommonMessages int
	EstimatedInputTokens                       int
	Reason                                     string
	LocalOnly                                  bool
}

// Only the live task frame keeps the last request's per-message hashes.
type requestPrefixState struct {
	InstructionsHash, ToolsHash string
	MessageHashes               []string
	Compacted                   bool `json:",omitempty"`
}

// Installation stages a shallow frame copy. Leave the original untouched on
// rollback. The mark survives failed dispatches until a new baseline commits.
func markPrefixCompaction(f *executionFrame) {
	var next requestPrefixState
	if f.Prefix != nil {
		next = *f.Prefix
	}
	next.Compacted = true
	f.Prefix = &next
}

func recordRequestPrefix(report *ContextReport, f *executionFrame, req core.Request, tokens int) {
	if f.summaryPlan() != nil {
		return
	}
	system := prompt.Result{Instructions: req.Instructions}.Text()
	p := &RequestPrefixReport{
		InstructionsHash: digest([]byte(system)), ToolsHash: digest(raw(req.Tools)),
		Messages: len(req.Messages), EstimatedInputTokens: tokens, LocalOnly: true,
	}
	prev := f.Prefix
	hashes := make([]string, len(req.Messages))
	for i, m := range req.Messages {
		// Ignore storage identities and provider-only sidecars.
		hashes[i] = digest(raw(core.Message{Role: m.Role, Text: m.Text, Parts: m.Parts}))
		if prev != nil && p.CommonMessages == i && i < len(prev.MessageHashes) && prev.MessageHashes[i] == hashes[i] {
			p.CommonMessages++
		}
	}
	if prev != nil {
		p.PreviousMessages = len(prev.MessageHashes)
	}
	switch {
	case prev == nil:
		p.Reason = "first"
	case prev.Compacted:
		p.Reason = "compacted"
	case p.InstructionsHash != prev.InstructionsHash:
		p.Reason = "instructions_changed"
	case p.ToolsHash != prev.ToolsHash:
		p.Reason = "tools_changed"
	case p.CommonMessages < p.PreviousMessages:
		p.Reason = "history_changed"
	case p.Messages > p.PreviousMessages:
		p.Reason = "append"
	default:
		p.Reason = "unchanged"
	}
	report.Prefix = p
	f.Prefix = &requestPrefixState{InstructionsHash: p.InstructionsHash, ToolsHash: p.ToolsHash, MessageHashes: hashes}
}
