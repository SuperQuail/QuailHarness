package workbench

import (
	"context"
	"errors"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestWindowDecisionRequiresNativeBridge(t *testing.T) {
	h := &host{}
	q := request{Op: "windowDecision", Key: "request", Decision: "confirm"}
	if _, err := h.call(t.Context(), q, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatal("browser accepted exit decision", err)
	}
	h.window = func(string, string) error { return nil }
	calls := 0
	h.exitDecision = func(_ context.Context, ticket, decision string) (bool, error) {
		calls++
		return ticket == "request" && decision == "confirm", nil
	}
	for _, invalid := range []request{
		{Op: q.Op, Decision: q.Decision},
		{Op: q.Op, Key: q.Key, Decision: "force"},
		{Op: q.Op, Key: q.Key, Decision: q.Decision, Action: "settings.close"},
	} {
		if _, err := h.call(t.Context(), invalid, nil); !errors.Is(err, core.ErrInvalid) {
			t.Fatal("invalid decision accepted", err)
		}
	}
	if out, err := h.call(t.Context(), q, nil); err != nil || out["ok"] != true || calls != 1 {
		t.Fatal(out, err, calls)
	}
}
