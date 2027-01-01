package app

import "github.com/superquail/quailharness/core"

// Calculate model limits outside the transaction. An empty request identity
// carries capacity or compaction state only, never a zero-token measurement.
func contextCapacity(model core.LanguageModel, modelID string, limit int) ContextUsage {
	window := core.ContextLimit(model, limit)
	return ContextUsage{
		ModelID: modelID, Window: window, Reserve: core.ContextReserve(model, window),
		Soft: core.CompactionThreshold(model, window), Source: ContextEstimate,
	}
}

func fittedUsage(model core.LanguageModel, window int, report ContextReport, b core.ContextBudget) ContextUsage {
	u := ContextUsage{
		RequestID: "request/" + report.TurnID, TurnID: report.TurnID, ModelID: report.ModelID,
		Window: window, Reserve: core.ContextReserve(model, window), Soft: b.Soft, Hard: b.Hard,
		UsedTokens: b.Tokens, Source: ContextEstimate,
	}
	if report.Tokens != nil {
		u.Source = ContextUpperBound
	} else if b.Calibrated {
		u.Source = ContextCalibrated
	}
	return u
}

func beginContextUsage(tx Transaction, r *runRow, taskID string, next ContextUsage, summary bool) error {
	prev, err := readContextUsage(tx, r.ID, taskID)
	if err != nil {
		return err
	}
	if summary {
		// Summary chunks are billed independently. Keep the ordinary input
		// while compacting and mark the interval only once across all chunks.
		if prev != nil {
			if prev.Compacting {
				return nil
			}
			next = *prev
		} else {
			next.RequestID, next.TurnID, next.UsedTokens, next.Source = "", "", 0, ContextEstimate
		}
		next.Compacting = true
	}
	next.Version = 1
	if prev != nil {
		next.Version += prev.Version
	}
	return saveContextUsage(tx, r, taskID, next)
}

func endContextCompaction(tx Transaction, r *runRow, taskID string, installed bool) error {
	u, err := readContextUsage(tx, r.ID, taskID)
	if err != nil || u == nil || !u.Compacting {
		return err
	}
	u.Compacting = false
	if installed {
		// The old input no longer exists. Only a fresh fitted dispatch can
		// measure the installed conversation, including its archive footer.
		u.RequestID, u.TurnID, u.UsedTokens, u.Source = "", "", 0, ContextEstimate
	}
	u.Version++
	return saveContextUsage(tx, r, taskID, *u)
}

// One physical request may settle after a change of model, including A→B→A.
// Keep its ledger entry, but only replace the exact outstanding projection.
func measureContextUsage(tx Transaction, r *runRow, t taskRow, sent ContextUsage, usage core.Usage, estimate int) (*core.ContextAnchor, error) {
	actual, ok := usage.ContextTokens()
	if !ok || t.Cancel || r.State == "CancelRequested" || t.ModelID != sent.ModelID {
		return nil, nil
	}
	prev, err := readContextUsage(tx, r.ID, t.ID)
	if err != nil || prev == nil || prev.RequestID != sent.RequestID || prev.TurnID != sent.TurnID ||
		prev.ModelID != sent.ModelID || prev.Compacting || prev.Source == ContextMeasured {
		return nil, err
	}
	prev.Version++
	prev.Source, prev.UsedTokens = ContextMeasured, actual
	if err := saveContextUsage(tx, r, t.ID, *prev); err != nil {
		return nil, err
	}
	return &core.ContextAnchor{Key: t.ModelID, Estimate: estimate, Actual: actual}, nil
}
