package core

import (
	"context"
	"errors"
	"sync"
)

type batchRunner interface {
	ToolBatchSize([]ProposedCall) int
	BatchContext(context.Context, string) context.Context
}

// nextToolGroup consumes a nonempty prefix. Only the owner of the turn
// mutates its checkpoint; a worker owns exactly one output and error slot.
func (a *Agent) nextToolGroup(ctx context.Context, plan *ToolPlan, pending []ProposedCall, loaded map[ToolRef]bool, markInFlight func() error) ([]ToolOutput, error) {
	n := 1
	runner, ok := a.cfg.Runner.(batchRunner)
	if ok && len(pending) > 1 {
		n = runner.ToolBatchSize(pending)
		if n < 1 || n > min(16, len(pending)) {
			return nil, ErrInvalid
		}
	}
	calls := pending[:n]
	authorized := make([]ToolContext, n)
	outputs := make([]ToolOutput, n)
	for i, call := range calls {
		tc, err := a.authorizeCall(ctx, call.CallID, plan.HostCall(call))
		if err != nil {
			if out, ok := FileToolFeedback(call, err); ok && errors.Is(err, ErrDenied) {
				outputs[i] = out
				continue
			}
			return nil, err
		}
		authorized[i] = tc
	}
	if n == 1 && outputs[0].CallID != "" {
		return outputs, nil
	}
	// Approval and validation failures leave the original proposal pending.
	// After this write a missing receipt anywhere blocks automatic replay.
	if err := markInFlight(); err != nil {
		return nil, err
	}
	if n == 1 {
		out, err := a.toolOutput(ctx, authorized[0], calls[0], loaded)
		return []ToolOutput{out}, err
	}
	groupID := uid()
	ctx = runner.BatchContext(ctx, groupID)
	for i := range authorized {
		authorized[i].RunID = groupID
		authorized[i].TaskID = groupID
		authorized[i].ActionID = uid()
	}
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range calls {
		if outputs[i].CallID != "" {
			continue
		}
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					errs[i] = ErrOutcomeUnknown
				}
			}()
			// Discovery and custom handlers always run alone. Parallel
			// calls cannot mutate the tool availability of the next turn.
			outputs[i], errs[i] = a.toolOutput(ctx, authorized[i], calls[i], loaded)
		})
	}
	wg.Wait()
	return outputs, errors.Join(errs...)
}
