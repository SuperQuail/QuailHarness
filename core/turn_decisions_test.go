package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestTurnCompactionDecisions(t *testing.T) {
	b := core.ContextBudget{Before: 8500, Soft: 8500, Target: 6250, Tokens: 6250, Hard: 8750}
	if b.NeedsCompaction() {
		t.Fatal("reached the target by trimming alone")
	}
	b.Tokens++
	if !b.NeedsCompaction() {
		t.Fatal("lost the pre-trim pressure reading")
	}
	rearm := b.CompactionRearmAt(10000)
	if rearm != 10548 || b.CompactionRearmAt(30000) != 11500 ||
		!b.CompactionArmed(0, rearm, false) || b.CompactionArmed(1, rearm, false) {
		t.Fatal("unexpected first attempt or rearm threshold", rearm)
	}
	b.Before, b.Tokens = b.Hard+1, b.Hard+1
	if !b.CompactionArmed(1, rearm, false) || b.CompactionArmed(1, rearm, true) ||
		!b.CompactionArmed(1, b.Before, true) || b.CompactionArmed(core.MaxAutomaticCompactions, b.Before, false) {
		t.Fatal("hard pressure may bypass rearm only after a successful installation and within the cap")
	}
}

func TestTurnOverflowDecisions(t *testing.T) {
	var req core.Request
	overflow := fmt.Errorf("provider: %w", core.ErrContextOverflow)
	if !req.CanRecoverOverflow(overflow, core.MaxOverflowRecoveries-1) || req.CanRecoverOverflow(overflow, core.MaxOverflowRecoveries) ||
		req.CanRecoverOverflow(core.ErrLimit, 0) || req.CanRecoverOverflow(errors.Join(overflow, context.Canceled), 0) ||
		req.CanRecoverOverflow(errors.Join(overflow, context.DeadlineExceeded), 0) || req.WithProtocol(&core.ProtocolState{}).CanRecoverOverflow(overflow, 0) {
		t.Fatal("unexpected overflow recovery eligibility")
	}
	failure := core.OverflowFailure(core.ErrLimit)
	if !errors.Is(failure, core.ErrContextOverflow) || !errors.Is(failure, core.ErrLimit) ||
		core.OverflowFailure(nil) != core.ErrContextOverflow || core.OverflowFailure(overflow) != overflow {
		t.Fatal("lost or duplicated overflow cause", failure)
	}
}

func TestTurnContinueWithPreviews(t *testing.T) {
	ref := core.ToolRef{Name: "lookup", Version: "1"}
	reply := core.Reply{Calls: []core.ProposedCall{{CallID: "one", Tool: ref}, {CallID: "two", Tool: ref}}}.RestoreContinuation(core.Request{})
	body := `"` + strings.Repeat("界", 1000) + `"`
	outputs := []core.ToolOutput{{CallID: "one", Data: json.RawMessage(body)}, {CallID: "two", Data: json.RawMessage(`"failed"`), Failed: true}}
	req, err := reply.ContinueWithPreviews(outputs, 2000, nil)
	if err != nil || len(req.Messages) != 3 || !strings.Contains(req.Messages[1].Text, `"truncated":true`) ||
		!req.Messages[2].Parts[0].Failed || req.Messages[2].Text != `"failed"` || string(outputs[0].Data) != body {
		t.Fatal("wrong preview, failed receipt or mutated source", err)
	}
	if _, err = reply.ContinueWithPreviews(outputs, 10, nil); !errors.Is(err, core.ErrLimit) {
		t.Fatal("unrepresentable batch", err)
	}
	unexpectedLocator := func(int) string {
		t.Fatal("locator called before validating the full batch")
		return ""
	}
	if _, err = reply.ContinueWithPreviews(outputs[:1], 2000, unexpectedLocator); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("incomplete receipts", err)
	}
	outputs[0], outputs[1] = outputs[1], outputs[0]
	if _, err = reply.ContinueWithPreviews(outputs, 2000, unexpectedLocator); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("misaligned receipts", err)
	}
}
