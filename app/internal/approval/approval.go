package approval

import (
	"context"
	"errors"
	"time"

	"github.com/superquail/quailharness/core"
)

// Proposal has two projections. Only the binding is authoritative at
// dispatch. History, prior confirmations and optional evidence inform the
// model and are represented by digests in the permanent audit.
type Proposal struct {
	ApprovalBinding
	Prompt
	SourcesDigest               string
	EvidenceIncomplete          bool
	TaskVersion, SessionVersion int64
}

type Draft struct {
	Snapshot Proposal
	Outcome  Outcome
}

type ResolveModel func(context.Context, string) (core.LanguageModel, error)

// Decide runs once per proposal. Deterministic rules still get an auditable
// single-use decision. Model reviews share one retry and inspection deadline.
func (r Reviewer) Decide(ctx context.Context, proposal Proposal, call core.ToolCall, rule bool, inputErr error, resolve ResolveModel) (Draft, error) {
	draft := Draft{Snapshot: proposal}
	started := time.Now().UTC()
	switch {
	case ctx.Err() != nil:
		draft.Outcome = Outcome{StartedAt: started, CompletedAt: started, FailureReason: "cancelled"}
		return draft, ctx.Err()
	case rule:
		reason := "Verified local read-only query."
		if call.Tool.Name == "job_output" {
			reason = "Output from a reviewed job in the current task."
		}
		draft.Outcome = RuleAllow(reason)
		return draft, nil
	case errors.Is(inputErr, ErrInputBudget):
		draft.Outcome = Outcome{StartedAt: started, CompletedAt: started, Source: "model", Category: Category(call.Tool.Name, call.Args), FailureReason: "input_budget"}
		return draft, nil
	case inputErr != nil:
		return Draft{}, inputErr
	}
	model, err := resolve(ctx, proposal.ModelID)
	if err != nil {
		draft.Outcome = Outcome{StartedAt: started, CompletedAt: time.Now().UTC(), FailureReason: "unavailable", Source: "model"}
		err = ctx.Err()
	} else {
		draft.Outcome, err = r.Review(ctx, model, &draft.Snapshot.Prompt)
	}
	draft.Outcome.Category = Category(call.Tool.Name, call.Args)
	return draft, err
}

func (draft Draft) Record(id, callID string) ApprovalReview {
	s, out := draft.Snapshot, draft.Outcome
	return ApprovalReview{
		ID: id, CallID: callID, ApprovalBinding: s.ApprovalBinding,
		TaskVersion: s.TaskVersion, SessionVersion: s.SessionVersion,
		EvidenceIncomplete: s.EvidenceIncomplete,
		SourcesDigest:      s.SourcesDigest, PromptDigest: s.PromptDigest, EvidenceDigest: s.EvidenceDigest,
		Decision: out.Decision, Risk: out.Risk, Reason: out.Reason,
		Source: out.Source, Category: out.Category, ReasonCode: out.ReasonCode,
		Inspections: out.Inspections, Attempts: out.Attempts,
		FailureReason: out.FailureReason, StaleReason: out.StaleReason,
		StartedAt: out.StartedAt, CompletedAt: out.CompletedAt, Usage: out.Usage,
	}
}
