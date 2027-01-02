package core

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"
)

// ErrReasoningIdle identifies a stalled reasoning stream. Usage accounting
// still recognizes the failure as a deadline, not a user cancellation.
var ErrReasoningIdle = fmt.Errorf("core: reasoning stream idle: %w", context.DeadlineExceeded)

const reasoningIdle = 240 * time.Second

// WithReasoningIdle applies a per-request idle deadline to a streaming
// adapter with an initialized HTTPClient. The callback gets a nil progress
// function on ordinary requests. Only decoded model output resets the clock.
func (c ModelConfig) WithReasoningIdle(ctx context.Context, req Request, stream bool, send func(context.Context, *http.Client, func()) error) error {
	if c.HTTPClient == nil || send == nil {
		return ErrInvalid
	}
	reasoning := req.ReasoningEffort != "" || c.ReasoningSummary || slices.ContainsFunc(c.ReasoningLevels, func(level string) bool {
		return level != "" && level != "none"
	})
	if !stream || req.ReasoningEffort == "none" || !reasoning {
		return send(ctx, c.HTTPClient, nil)
	}
	client := *c.HTTPClient
	if c.DefaultHTTPTimeout {
		client.Timeout = 0
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(reasoningIdle, func() { cancel(ErrReasoningIdle) })
	defer timer.Stop()
	err := send(ctx, &client, func() { timer.Reset(reasoningIdle) })
	if context.Cause(ctx) == ErrReasoningIdle {
		return ErrReasoningIdle
	}
	return err
}
