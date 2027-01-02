package core

import (
	"context"
)

// UsageEstimator is an optional LanguageModel capability. EstimateUsage must
// return upper bounds for one Generate call, including tool schemas and images.
// Use non-nil pointers for known amounts, even zero. Token limits need both
// InputTokens and OutputTokens. An estimate must not itself dispatch a model.
type UsageEstimator interface {
	EstimateUsage(context.Context, Request) (Usage, error)
}

// The offline adapter has no bill. Neither adapter promises a token bound.
// A host can wrap a configured model with its own pricing and token limits.
func (m *Model) EstimateUsage(ctx context.Context, _ Request) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	if m == nil || m.cfg.Protocol != "mock" {
		return Usage{}, ErrUnsupported
	}
	return Usage{CostMicroUSD: new(int64)}, nil
}
