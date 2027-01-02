package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func stepLimitRegistry(t *testing.T, run func(context.Context, int) (json.RawMessage, error)) *ToolRegistry {
	t.Helper()
	reg := NewToolRegistry()
	def := ToolDef{
		Ref:         ToolRef{Name: "tick", Version: "1"},
		Description: "Record one counted tick.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"],"additionalProperties":false}`),
	}
	if err := reg.Register(def, func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var in struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, err
		}
		return run(ctx, in.N)
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func tickProposal(n int) Reply {
	return Reply{Calls: []ProposedCall{{
		CallID: fmt.Sprintf("tick-%d", n),
		Tool:   ToolRef{Name: "tick"},
		Args:   json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)),
	}}}
}

func countToolMessages(req Request) int {
	n := 0
	for _, m := range req.Messages {
		if m.Role == "tool" {
			n++
		}
	}
	return n
}

func TestCoreAgentDefaultMaxStepsBeyond32(t *testing.T) {
	const rounds = 40
	var toolRuns atomic.Int32
	reg := stepLimitRegistry(t, func(_ context.Context, n int) (json.RawMessage, error) {
		call := int(toolRuns.Add(1))
		if n != call {
			return nil, fmt.Errorf("tick %d executed at position %d", n, call)
		}
		return json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)), nil
	})
	var modelCalls atomic.Int32
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		modelCalls.Add(1)
		done := countToolMessages(req)
		if done >= rounds {
			return Reply{Text: fmt.Sprintf("completed %d tool rounds", done)}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if done > 0 && (last.Role != "tool" || len(last.Parts) != 1 || last.Parts[0].CallID != fmt.Sprintf("tick-%d", done)) {
			return Reply{}, fmt.Errorf("unexpected tool continuation at %d: %+v", done, last)
		}
		return tickProposal(done + 1), nil
	})
	a, err := NewAgent(AgentConfig{Model: model, Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	if a.cfg.MaxSteps != 0 {
		t.Fatalf("default MaxSteps = %d, want 0 (unlimited)", a.cfg.MaxSteps)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	reply, err := a.Run(ctx, "run forty tool rounds")
	if err != nil || reply.Text != "completed 40 tool rounds" || modelCalls.Load() != rounds+1 || toolRuns.Load() != rounds {
		t.Fatalf("reply=%+v err=%v modelCalls=%d toolRuns=%d", reply, err, modelCalls.Load(), toolRuns.Load())
	}
}

func TestCoreAgentResumeDefaultMaxStepsBeyond32(t *testing.T) {
	const rounds = 36
	var toolRuns atomic.Int32
	reg := stepLimitRegistry(t, func(_ context.Context, n int) (json.RawMessage, error) {
		toolRuns.Add(1)
		return json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)), nil
	})
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		done := countToolMessages(req)
		if done >= rounds {
			return Reply{Text: "resumed to completion"}, nil
		}
		return tickProposal(done + 1), nil
	})
	a, err := NewAgent(AgentConfig{Model: model, Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := BeginTurn(History{}, Message{Text: "start"})
	if err != nil {
		t.Fatal(err)
	}
	pause := errors.New("pause for checkpoint")
	var saved Checkpoint
	_, err = a.Resume(t.Context(), cp, func(next Checkpoint) error {
		if !next.InFlight && next.Steps == 20 && next.Pending != nil {
			saved = next
			return pause
		}
		return nil
	})
	if !errors.Is(err, pause) || saved.Steps != 20 || toolRuns.Load() != 19 {
		t.Fatalf("pause err=%v steps=%d toolRuns=%d", err, saved.Steps, toolRuns.Load())
	}
	out, err := a.Resume(t.Context(), saved, nil)
	if err != nil || out.Reply.Text != "resumed to completion" || toolRuns.Load() != rounds {
		t.Fatalf("resume reply=%+v err=%v toolRuns=%d", out.Reply, err, toolRuns.Load())
	}
}

func TestCoreAgentExplicitMaxStepsAndNegative(t *testing.T) {
	var modelCalls, toolRuns atomic.Int32
	reg := stepLimitRegistry(t, func(_ context.Context, n int) (json.RawMessage, error) {
		toolRuns.Add(1)
		return json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)), nil
	})
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		modelCalls.Add(1)
		return tickProposal(countToolMessages(req) + 1), nil
	})
	a, err := NewAgent(AgentConfig{Model: model, Tools: reg, MaxSteps: 20})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Run(t.Context(), "never finish")
	if !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "maximum model steps reached (20)") ||
		modelCalls.Load() != 20 || toolRuns.Load() != 19 {
		t.Fatalf("err=%v modelCalls=%d toolRuns=%d", err, modelCalls.Load(), toolRuns.Load())
	}
	if _, err = NewAgent(AgentConfig{Model: model, MaxSteps: -1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative MaxSteps error = %v, want ErrInvalid", err)
	}
}

func TestCoreAgentUnlimitedCancellation(t *testing.T) {
	var modelCalls atomic.Int32
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		modelCalls.Add(1)
		return tickProposal(countToolMessages(req) + 1), nil
	})
	reg := stepLimitRegistry(t, func(_ context.Context, n int) (json.RawMessage, error) {
		return json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)), nil
	})
	a, err := NewAgent(AgentConfig{Model: model, Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	preCancelled, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	if _, err = a.Run(preCancelled, "cancel before dispatch"); !errors.Is(err, context.Canceled) || modelCalls.Load() != 0 {
		t.Fatalf("pre-cancelled run err=%v modelCalls=%d", err, modelCalls.Load())
	}

	var toolRuns atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reg = stepLimitRegistry(t, func(_ context.Context, n int) (json.RawMessage, error) {
		toolRuns.Add(1)
		if n == 18 {
			// Past the old 16-step default, cancellation still stops the loop.
			cancel()
		}
		return json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)), nil
	})
	model = ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		modelCalls.Add(1)
		return tickProposal(countToolMessages(req) + 1), nil
	})
	a, err = NewAgent(AgentConfig{Model: model, Tools: reg})
	if err != nil {
		t.Fatal(err)
	}
	modelCalls.Store(0)
	if _, err = a.Run(ctx, "cancel during tools"); !errors.Is(err, context.Canceled) ||
		modelCalls.Load() != 18 || toolRuns.Load() != 18 {
		t.Fatalf("mid-run cancel err=%v modelCalls=%d toolRuns=%d", err, modelCalls.Load(), toolRuns.Load())
	}
}
