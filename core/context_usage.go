package core

import (
	"fmt"
	"math"
)

// ContextAnchor is a provider-reported input-token measurement. It corrects
// the byte heuristic only while the current request is an extension of the
// anchored request. Key identifies the model or connection that reported it.
type ContextAnchor struct {
	Key      string
	Estimate int
	Actual   int
}

// Tokens applies a smooth calibration: keep the measured prefix and add the
// estimate of what has been appended. A shorter request stays at the measured
// value rather than pretending the provider gave us a refund.
func (a *ContextAnchor) Tokens(estimate int) int {
	if a == nil || a.Actual <= 0 || a.Estimate <= 0 || estimate <= a.Estimate {
		if a == nil || a.Actual <= 0 {
			return estimate
		}
		return a.Actual
	}
	delta := estimate - a.Estimate
	if a.Actual > math.MaxInt-delta {
		return math.MaxInt
	}
	return a.Actual + delta
}

// ContextTokens returns the total prompt-side tokens reported by a provider:
// uncached input plus cache reads and cache writes. False means no usable
// measurement was reported.
func (u Usage) ContextTokens() (int, bool) {
	if u.InputTokens == nil {
		return 0, false
	}
	total := 0
	for _, n := range []*int64{u.InputTokens, u.CacheReadTokens, u.CacheWriteTokens} {
		if n == nil {
			continue
		}
		if *n < 0 || *n > int64(math.MaxInt-total) {
			return 0, false
		}
		total += int(*n)
	}
	return total, true
}

const MaxAutomaticCompactions = 4

// contextModelKey changes whenever the model or connection changes. A custom
// LanguageModel without an identity only trusts measurements inside its type.
func contextModelKey(model LanguageModel) string {
	if m, ok := model.(interface{ ProtocolIdentity() string }); ok {
		return m.ProtocolIdentity()
	}
	if m, ok := model.(interface{ RemoteID() string }); ok {
		return m.RemoteID()
	}
	return fmt.Sprintf("%T", model)
}

// ContextReserve keeps the full configured output allowance, even when it
// exceeds half the window. An unknown output size uses a planning margin.
func ContextReserve(model LanguageModel, window int) int {
	return contextLimits(model, window).reserve
}

// CompactionThreshold rounds the 85% line up and leaves room for the answer.
func CompactionThreshold(model LanguageModel, window int) int {
	return contextLimits(model, window).Soft
}
