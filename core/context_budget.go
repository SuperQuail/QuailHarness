package core

import (
	"errors"
	"slices"
)

// ContextBudget describes the final request. Estimate is the local size to
// save alongside the next usage receipt. Tokens drives admission and rearm.
type ContextBudget struct {
	Estimate, Tokens int
	Before, Target   int // pressure before tool trimming, desired post-compaction input
	Soft, Hard       int
	Calibrated       bool // Tokens used a valid anchor on the final fitted view
	reserve          int
	protocolOwner    string // verified adapter binding for in-place turn summaries
}

// NormalizeMaxOutputTokens resolves a configured output allowance that meets
// or exceeds the context window. Such an allowance cannot be reserved on top
// of input or sent alongside it; use one eighth of the window for both the
// budget reserve and the outbound max_tokens cap. Unknown (zero) and smaller
// limits are returned unchanged.
func NormalizeMaxOutputTokens(window, maxOutput int) int {
	if window > 0 && maxOutput >= window {
		return max(window/8, 1)
	}
	return maxOutput
}

func contextLimits(model LanguageModel, window int) ContextBudget {
	if window <= 0 {
		return ContextBudget{}
	}
	b := ContextBudget{Hard: window}
	if m, ok := model.(interface{ MaxOutputTokens() int }); ok {
		b.reserve = min(window, m.MaxOutputTokens())
	}
	if b.reserve > 0 {
		b.Hard -= b.reserve
	} else {
		// Keep the existing fallback for ordinary requests when a summary
		// fails and the provider hasn't specified a maximum output size.
		b.reserve = min(4096, window/8)
	}
	b.Soft = min(window-(window/100*15+window%100*15/100), window-b.reserve)
	b.Target = min(window/8*5+window%8*5/8, window-b.reserve)
	return b
}

// WithToolPreviews reprojects a host-supplied or restored message view at
// the dispatch window. Raw messages and protocol sidecars stay intact.
func (r Request) WithToolPreviews(window int) (Request, error) {
	if !slices.ContainsFunc(r.Messages, func(m Message) bool { return m.Role == "tool" }) {
		return r, nil
	}
	r.Messages = slices.Clone(r.Messages)
	if err := previewHistory(r.Messages, window); err != nil {
		return Request{}, err
	}
	return r, nil
}

// FitContext measures the complete model request before trimming old results.
// fit, if supplied, fits optional instructions and returns a reliable input
// upper bound when available. It must only estimate, never reserve or dispatch.
// The caller can still compact history before enforcing the final hard limit.
func FitContext(req *Request, model LanguageModel, window int, anchor *ContextAnchor, fit func(*Request) (*int, error)) (ContextBudget, error) {
	b := contextLimits(model, window)
	if req.protocol != nil {
		if !req.acceptsAdapter(model) {
			return b, ErrDenied
		}
		b.protocolOwner = req.protocol.Owner
	}
	measure := func() error {
		var bound *int
		var err error
		if fit != nil {
			bound, err = fit(req)
		}
		b.Estimate = EstimateContextTokens(*req)
		b.Tokens = b.Estimate
		b.Calibrated = false
		if bound != nil {
			b.Tokens = *bound
		} else if anchor != nil && anchor.Estimate > 0 && b.Estimate >= anchor.Estimate {
			b.Calibrated = anchor.Actual > 0
			b.Tokens = anchor.Tokens(b.Estimate)
		}
		return err
	}
	err := measure()
	b.Before = b.Tokens
	if err != nil && !errors.Is(err, ErrBudgetExceeded) {
		return b, err
	}
	if trimmed, changed := TrimToolResultsForPressure(*req, b.Soft, b.Tokens); changed {
		*req = trimmed
		// The measured prefix itself was edited. It can no longer calibrate
		// this request, even if the new suffix more than offsets the change.
		anchor = nil
		err = measure()
		if err != nil && !errors.Is(err, ErrBudgetExceeded) {
			return b, err
		}
	}
	// The newest batch is protected from ordinary pressure trimming. If it
	// would consume the answer margin, size just its bodies to the remaining
	// room. Leave all message and protocol framing in the input estimate.
	end := len(req.Messages)
	// A host can append user instructions after closing the proposal. They
	// take space too and must stay in their original position, intact.
	for end > 0 && req.Messages[end-1].Role == "user" {
		end--
	}
	start := end
	for start > 0 && req.Messages[start-1].Role == "tool" {
		start--
	}
	if start == end || start == 0 || !closedToolBatch(req.Messages[start-1], req.Messages[start:end]) {
		return b, err
	}
	b.Hard = window - b.reserve
	if b.Tokens <= b.Hard {
		return b, err
	}
	room := b.Hard - b.Tokens
	for _, m := range req.Messages[start:end] {
		room += textTokens(m.Parts[0].Text)
	}
	if room <= 0 {
		return b, err
	}
	// The allocator shares one tenth of its window across the whole reply.
	// A failed projection leaves the over-limit request for compaction or
	// rejection. Never consume the original receipts a second time.
	batch := slices.Clone(req.Messages[start-1 : end])
	if previewHistory(batch, min(window, room*10)) != nil {
		return b, err
	}
	req.Messages = slices.Concat(req.Messages[:start-1], batch, req.Messages[end:])
	err = measure()
	return b, err
}
