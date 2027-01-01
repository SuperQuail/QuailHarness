package app

import (
	"context"
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

const modelRetryLimit = 5

// The next attempt is checkpointed with the failed dispatch's receipt. Its
// deadline and count survive a restart, but only for the same model step.
type modelRetry struct {
	Attempt                  int
	At                       time.Time
	ModelID, ReasoningEffort string
}

func (f *executionFrame) nextModelRetry(t taskRow, r runRow) *modelRetry {
	if t.Cancel || r.State == "CancelRequested" || strings.HasPrefix(r.Key, "bot.send.") ||
		t.MaxSteps > 0 && f.Steps >= t.MaxSteps ||
		t.Budget.Calls > 0 && t.Consumed.Calls >= t.Budget.Calls ||
		r.Limits.Calls > 0 && r.Result.Usage.Calls >= r.Limits.Calls {
		return nil
	}
	attempt := 1
	if f.ModelRetry != nil {
		attempt = f.ModelRetry.Attempt + 1
	}
	if attempt > modelRetryLimit {
		return nil
	}
	at := now().Add(time.Second)
	if deadline := taskDeadline(r, t); !deadline.IsZero() && !at.Before(deadline) {
		return nil
	}
	return &modelRetry{Attempt: attempt, At: at, ModelID: t.ModelID, ReasoningEffort: t.ReasoningEffort}
}

var temporaryModelHTTP = regexp.MustCompile(`^(?:(?:model provider|provider|gateway) )?HTTP (?:408|429|5[0-9]{2})(?:$|:| )`)

// Match the adapters' fixed diagnostics. In particular, a provider error
// with an unrecognized suffix is not the generic provider error.
func modelRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, errUnknown) ||
		errors.Is(err, core.ErrUnknown) || errors.Is(err, core.ErrOutcomeUnknown) ||
		errors.Is(err, core.ErrContextOverflow) || errors.Is(err, core.ErrBudgetExceeded) ||
		errors.Is(err, core.ErrDenied) || errors.Is(err, core.ErrLimit) || errors.Is(err, core.ErrUnsupported) {
		return false
	}
	const provider = "model provider returned an error"
	message := err.Error()
	switch message {
	case provider, provider + ": rate_limit", provider + ": overloaded", provider + ": server_error", provider + ": timeout",
		"model provider returned a streaming error", "gateway transport failed",
		"core: invalid: incomplete model response", "core: invalid: incomplete gateway response", "core: invalid: incomplete gateway stream":
		return true
	}
	if errors.Is(err, core.ErrInvalid) || strings.HasPrefix(message, provider) {
		return false
	}
	if temporaryModelHTTP.MatchString(message) {
		return true
	}
	// A client timeout is independent of the worker's deadline. The caller
	// checks the live worker context and budget before scheduling a retry.
	var network net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, net.ErrClosed) || errors.As(err, &network) && network.Timeout() {
		return true
	}
	// Limit text matching to known connection failures, including Winsock.
	// TLS verification, malformed addresses and permanent DNS failures stop.
	message = strings.ToLower(strings.TrimPrefix(message, "model transport: "))
	for _, cause := range []string{
		"eof", "unexpected eof", "connection reset by peer", "connection refused", "connection aborted", "broken pipe",
		"i/o timeout", "connection timed out", "tls handshake timeout", "temporary failure in name resolution",
		"an existing connection was forcibly closed by the remote host.", "no connection could be made because the target machine actively refused it.",
	} {
		if message == cause || strings.HasSuffix(message, ": "+cause) {
			return true
		}
	}
	return false
}
