package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core/prompt"
)

// TurnResult is the complete raw outcome of one turn. History is the next
// host-owned snapshot: previous raw messages and compactions plus the new
// input, every intermediate tool exchange, the final assistant message and
// any compaction applied during the turn.
type TurnResult struct {
	History         History
	Compaction      *Compaction  // last compaction applied during this turn
	Compactions     []Compaction // committed history compactions only
	TurnCompactions int          // stage summaries installed in the request view only
	SummaryUsage    []Usage
	Reply           Reply
}

// Assemble returns an independent model context with the new input last.
func Assemble(history []Message, input Message) []Message {
	return append(cloneMessages(history), cloneMessages([]Message{input})[0])
}

// TurnMessages builds the appendable delta without assigning host identities.
func TurnMessages(input Message, reply Reply) []Message {
	if input.Role == "" {
		input.Role = "user"
	}
	return cloneMessages([]Message{input, {Role: "assistant", Text: reply.Text, Parts: reply.Parts, replay: reply.replay}})
}

// RunTurn invokes a model against a caller-supplied complete history. No
// storage, session, workspace or tool registry is required.
func RunTurn(ctx context.Context, model LanguageModel, history History, input Message) (TurnResult, error) {
	a, err := NewAgent(AgentConfig{Model: model})
	if err != nil {
		return TurnResult{}, err
	}
	return a.RunTurn(ctx, history, input)
}

// Checkpoint is trusted, private execution state, separate from chat history.
// Save only through the host's protected storage. An in-flight operation has
// no settled receipt and cannot be replayed automatically.
type Checkpoint struct {
	SummarySkipped      bool
	Compaction          *Compaction
	Compactions         []Compaction
	SummaryPlan         *CompactionPlan
	TurnPlan            *TurnCompactionPlan
	TurnCompactions     int
	SummaryUsage        []Usage
	ContextAnchor       *ContextAnchor
	AutoCompactionCount int
	CompactionRearmAt   int
	OverflowRecoveries  int     // emergency compactions started for this task
	OverflowForced      bool    // provider-confirmed overflow requires a forced compaction
	OverflowRetry       bool    // an emergency compaction is installed; the next dispatch is its retry
	History             History // raw transcript, including this turn's settled messages
	RawInputIndex       int     // input position in History.Messages
	Messages            []Message
	InputIndex          int
	Steps               int
	Loaded              []ToolRef
	Protocol            *ProtocolState
	Files               FileVersions
	Plan                *ToolPlan `json:",omitempty"`
	Pending             *Reply
	Outputs             []ToolOutput
	Final               *Reply
	InFlight            bool
}

var ErrUnknown = errors.New("core: operation outcome unknown")

// MaxOverflowRecoveries bounds provider-confirmed context-overflow recoveries
// per task. Each recovery is one forced emergency compaction and retry. The
// count and forced state are checkpointed so restart cannot retry forever.
const MaxOverflowRecoveries = 2

// BeginTurn prepares a resumable turn from the complete host history. The
// caller decides whether to save it.
func BeginTurn(history History, input Message) (Checkpoint, error) {
	if input.Role == "" {
		input.Role = "user"
	}
	if input.Role != "user" || (strings.TrimSpace(input.Text) == "" && len(input.Parts) == 0) {
		return Checkpoint{}, ErrInvalid
	}
	view, err := history.Context()
	if err != nil {
		return Checkpoint{}, err
	}
	raw := history.Clone()
	raw.Messages = append(raw.Messages, cloneMessages([]Message{input})...)
	return Checkpoint{
		History:       raw,
		RawInputIndex: len(history.Messages),
		Messages:      Assemble(view, input),
		InputIndex:    len(view),
	}, nil
}

func (a *Agent) RunTurn(ctx context.Context, history History, input Message) (TurnResult, error) {
	if err := ctx.Err(); err != nil {
		return TurnResult{}, err
	}
	cp, err := BeginTurn(history, input)
	if err != nil {
		return TurnResult{}, err
	}
	return a.runCheckpoint(ctx, cp, nil)
}

// SaveCheckpoint must atomically replace the host's latest checkpoint.
// A save failure stops execution before any subsequent external action.
type SaveCheckpoint func(Checkpoint) error

func (s Checkpoint) clone() (Checkpoint, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return Checkpoint{}, err
	}
	var copy Checkpoint
	err = json.Unmarshal(b, &copy)
	return copy, err
}

// Resume continues the latest trusted checkpoint with the caller's current
// tool registry and policy. A final receipt is returned without another call.
func (a *Agent) Resume(ctx context.Context, checkpoint Checkpoint, save SaveCheckpoint) (TurnResult, error) {
	if checkpoint.InFlight {
		return TurnResult{}, ErrUnknown
	}
	cp, err := checkpoint.clone()
	if err != nil {
		return TurnResult{}, err
	}
	return a.runCheckpoint(ctx, cp, save)
}

func (cp *Checkpoint) activeSummary() *CompactionPlan {
	if cp.TurnPlan != nil {
		return &cp.TurnPlan.Summary
	}
	return cp.SummaryPlan
}

func (cp *Checkpoint) planSummary(req Request, window int, budget ContextBudget, forced bool) error {
	plan, err := PlanTurnCompaction(req, cp.InputIndex, window, budget, forced)
	if err == nil {
		cp.TurnPlan = &plan
	} else {
		if !errors.Is(err, ErrNotFound) || cp.Protocol != nil || cp.RawInputIndex == 0 {
			return err
		}
		h := History{Messages: cp.History.Messages[:cp.RawInputIndex], Compactions: cp.History.Compactions}
		if n := len(h.Compactions); n > 0 && h.Compactions[n-1].Count == cp.RawInputIndex {
			return ErrNotFound
		}
		id := "turn-" + digest(raw(h.Messages))
		if forced {
			id = fmt.Sprintf("overflow-%d-%s", cp.OverflowRecoveries, digest(raw(h.Messages)))
		}
		p, err := h.PlanCompactionForBudget(id, window, budget)
		if err != nil {
			return err
		}
		cp.SummaryPlan = &p
	}
	cp.SummarySkipped = false
	return nil
}

func (cp *Checkpoint) skipSummary(budget ContextBudget, window int) {
	cp.SummarySkipped = true
	cp.SummaryPlan, cp.TurnPlan = nil, nil
	cp.AutoCompactionCount++
	cp.CompactionRearmAt = budget.CompactionRearmAt(window)
}

// Build and check a candidate without changing the last settled frame. A new
// committed handoff must not resurrect exchanges already folded in this turn.
func (cp *Checkpoint) installSummary(full Request, model LanguageModel, window int) error {
	post := full
	input := cp.InputIndex
	if cp.TurnPlan != nil {
		messages, err := cp.TurnPlan.Install(cp.Messages, cp.Protocol)
		if err != nil {
			return err
		}
		post.Messages = messages
	} else {
		mark := cp.SummaryPlan.Mark
		if mark.Count != cp.RawInputIndex || cp.Protocol != nil {
			return ErrConflict
		}
		prefix := History{Messages: cp.History.Messages[:cp.RawInputIndex], Compactions: []Compaction{mark}}
		visible, err := prefix.Context()
		if err != nil {
			return err
		}
		if err = previewHistory(visible, window); err != nil {
			return err
		}
		ProjectFileMessages(visible)
		input = len(visible)
		post.Messages = append(visible, cp.Messages[cp.InputIndex:]...)
	}
	// A new view invalidates the old input measurement. Compare both
	// requests locally, including the exact same tools, prompt and protocol.
	if EstimateContextTokens(post) >= EstimateContextTokens(full) {
		return ErrLimit
	}
	budget, err := FitContext(&post, model, window, nil, nil)
	if err != nil {
		return err
	}
	if budget.Hard <= 0 || budget.Tokens > budget.Hard {
		return ErrLimit
	}
	if cp.TurnPlan != nil {
		cp.TurnCompactions++
	} else {
		mark := cp.SummaryPlan.Mark
		cp.History.Compactions = append(cp.History.Compactions, mark)
		cp.Compaction = &mark
		cp.Compactions = append(cp.Compactions, mark)
	}
	cp.Messages, cp.InputIndex = post.Messages, input
	cp.SummaryPlan, cp.TurnPlan, cp.ContextAnchor = nil, nil, nil
	cp.SummarySkipped = false
	cp.AutoCompactionCount++
	cp.CompactionRearmAt = compactionRearmAt(budget.Tokens, window)
	cp.OverflowRetry = cp.OverflowForced
	return nil
}

func (a *Agent) runCheckpoint(ctx context.Context, cp Checkpoint, save SaveCheckpoint) (TurnResult, error) {
	if cp.InputIndex < 0 || cp.InputIndex >= len(cp.Messages) || cp.Messages[cp.InputIndex].Role != "user" || cp.Steps < 0 ||
		cp.RawInputIndex < 0 || cp.RawInputIndex >= len(cp.History.Messages) || cp.History.Messages[cp.RawInputIndex].Role != "user" ||
		(cp.Final != nil && (cp.Pending != nil || len(cp.Final.Calls) > 0)) ||
		(cp.Pending == nil && (len(cp.Outputs) > 0 || cp.Plan != nil)) || cp.TurnCompactions < 0 ||
		(cp.TurnPlan != nil && (cp.SummaryPlan != nil || cp.TurnPlan.InputIndex != cp.InputIndex)) ||
		((cp.SummaryPlan != nil || cp.TurnPlan != nil) && (cp.Pending != nil || cp.Final != nil || cp.OverflowRetry)) ||
		(cp.SummaryPlan != nil && cp.Protocol != nil) ||
		cp.OverflowRecoveries < 0 || cp.OverflowRecoveries > MaxOverflowRecoveries ||
		(!cp.OverflowForced && cp.OverflowRetry) {
		return TurnResult{}, ErrInvalid
	}
	if err := cp.History.validate(); err != nil {
		return TurnResult{}, err
	}
	window := ContextLimit(a.cfg.Model, a.cfg.ContextWindow)
	// BeginTurn has no model. Project its detached view here, including when
	// resuming an older snapshot with a different window. A final receipt
	// needs no dispatch and must remain readable at any window size.
	if cp.Final == nil {
		if err := cp.Files.Bind("", a.cfg.Root, WorkspaceRef{}, a.cfg.Runner); err != nil {
			return TurnResult{}, err
		}
		if err := previewHistory(cp.Messages, window); err != nil {
			return TurnResult{}, err
		}
		ProjectFileMessages(cp.Messages)
	}
	// Rebuild the default prefix on resume, then keep valid selections in
	// admission order. A newly loaded tool never shifts an existing schema.
	defs := make(map[ToolRef]ToolDef, len(a.defs))
	previous := cp.Loaded
	cp.Loaded = nil
	for _, d := range a.defs {
		defs[d.Ref] = d
		if DefaultTool(d.Ref.Name) {
			cp.Loaded = append(cp.Loaded, d.Ref)
		}
	}
	slices.SortFunc(cp.Loaded, func(a, b ToolRef) int { return strings.Compare(a.Name, b.Name) })
	for _, ref := range previous {
		if _, ok := defs[ref]; ok && !DefaultTool(ref.Name) && !slices.Contains(cp.Loaded, ref) {
			cp.Loaded = append(cp.Loaded, ref)
		}
	}
	persist := func(inFlight bool) error {
		cp.InFlight = inFlight
		if save == nil {
			return nil
		}
		snap, err := cp.clone()
		if err != nil {
			return err
		}
		return save(snap)
	}
	// abandonOverflow clears forced recovery state before reporting a terminal
	// overflow. The cleared state is persisted so a resume cannot repeat it.
	abandonOverflow := func(cause error) error {
		cp.OverflowForced, cp.OverflowRetry = false, false
		if err := persist(false); err != nil {
			return err
		}
		return OverflowFailure(cause)
	}
	for {
		if err := ctx.Err(); err != nil {
			return TurnResult{}, err
		}
		if cp.Final != nil {
			return TurnResult{History: cp.History.Clone(), Reply: *cp.Final, Compaction: cp.Compaction, Compactions: slices.Clone(cp.Compactions), TurnCompactions: cp.TurnCompactions, SummaryUsage: slices.Clone(cp.SummaryUsage)}, nil
		}
		if a.cfg.MaxSteps > 0 && cp.Steps >= a.cfg.MaxSteps {
			err := fmt.Errorf("%w: maximum model steps reached (%d)", ErrLimit, a.cfg.MaxSteps)
			if cp.OverflowForced {
				return TurnResult{}, abandonOverflow(err)
			}
			return TurnResult{}, err
		}
		req := Request{Messages: cp.Messages}.WithProtocol(cp.Protocol)
		var names []string
		for _, ref := range cp.Loaded {
			names = append(names, ref.Name)
			req.Tools = append(req.Tools, ModelTool(defs[ref]))
		}
		if cp.Pending == nil {
			if a.cfg.Prompt != nil {
				built, err := a.cfg.Prompt.BuildWith(ctx, prompt.Input{ToolNames: names})
				if err != nil {
					return TurnResult{}, err
				}
				req.Instructions = built.Instructions
			}
			anchor := cp.ContextAnchor
			if anchor != nil && anchor.Key != contextModelKey(a.cfg.Model) {
				anchor = nil
			}
			full := req // preserve the pre-trim request for selection and rollback
			budget, err := FitContext(&req, a.cfg.Model, window, anchor, nil)
			if err != nil {
				return TurnResult{}, err
			}
			tokens, hard := budget.Tokens, budget.Hard
			forced := cp.OverflowForced && !cp.OverflowRetry
			auto := budget.NeedsCompaction() && budget.CompactionArmed(cp.AutoCompactionCount, cp.CompactionRearmAt, cp.SummarySkipped)
			if !cp.OverflowRetry && cp.activeSummary() == nil && (forced || auto) {
				if forced && cp.OverflowRecoveries < 1 {
					return TurnResult{}, abandonOverflow(nil)
				}
				err = cp.planSummary(full, window, budget, forced)
				if err != nil && forced {
					return TurnResult{}, abandonOverflow(err)
				}
				if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrLimit) && !errors.Is(err, ErrDenied) {
					return TurnResult{}, err
				}
				if err != nil && !errors.Is(err, ErrNotFound) {
					cp.skipSummary(budget, window)
				}
			}
			if p := cp.activeSummary(); p != nil {
				if !p.Done() {
					summaryReq, er := p.checkedRequest(a.cfg.Model, window)
					if er == nil {
						if err := persist(true); err != nil {
							return TurnResult{}, err
						}
						var summary Reply
						summary, er = Generate(ctx, a.cfg.Model, summaryReq)
						cp.SummaryUsage = append(cp.SummaryUsage, summary.Usage)
						if er == nil {
							er = p.Accept(summary)
						}
					}
					if er != nil {
						if ctx.Err() != nil || errors.Is(er, context.Canceled) {
							return TurnResult{}, er
						}
						cp.skipSummary(budget, window)
						if forced {
							return TurnResult{}, abandonOverflow(er)
						}
					}
				} else if er := cp.installSummary(full, a.cfg.Model, window); er != nil {
					cp.skipSummary(budget, window)
					if forced {
						return TurnResult{}, abandonOverflow(er)
					}
					if !errors.Is(er, ErrLimit) {
						return TurnResult{}, er
					}
				}
				// Save both the accepted chunk and the eventual installation.
				// A restart at either point must not regenerate that handoff.
				if err := persist(false); err != nil {
					return TurnResult{}, err
				}
				continue
			}
			if tokens > hard || hard <= 0 {
				if cp.OverflowForced {
					return TurnResult{}, abandonOverflow(ErrLimit)
				}
				return TurnResult{}, ErrLimit
			}
			sentEstimate := budget.Estimate
			cp.Messages = req.Messages
			cp.Steps++
			if err := persist(true); err != nil {
				return TurnResult{}, err
			}
			reply, err := Generate(ctx, a.cfg.Model, req)
			if err != nil {
				if req.CanRecoverOverflow(err, cp.OverflowRecoveries) {
					cp.OverflowRecoveries++
					cp.OverflowForced, cp.OverflowRetry = true, false
					if perr := persist(false); perr != nil {
						return TurnResult{}, perr
					}
					continue
				}
				if confirmedOverflow(err) {
					return TurnResult{}, abandonOverflow(nil)
				}
				return TurnResult{}, err
			}
			cp.OverflowForced, cp.OverflowRetry = false, false
			if actual, ok := reply.Usage.ContextTokens(); ok {
				cp.ContextAnchor = &ContextAnchor{Key: contextModelKey(a.cfg.Model), Estimate: sentEstimate, Actual: actual}
			} else {
				cp.ContextAnchor = nil
			}
			cp.Files.Delivered(req.Messages)
			cp.Protocol = reply.ProtocolState()
			if len(reply.Calls) == 0 {
				cp.Final = &reply
				cp.History.Messages = append(cp.History.Messages, Message{Role: "assistant", Text: reply.Text, Parts: slices.Clone(reply.Parts), replay: reply.replay})
			} else {
				cp.Plan, err = cp.Files.PlanTools(req.Tools, reply.Calls, nil)
				if err != nil {
					return TurnResult{}, err
				}
				cp.Pending = &reply
			}
			if err := persist(false); err != nil {
				return TurnResult{}, err
			}
			continue
		}
		reply := cp.Pending.RestoreContinuation(req)
		if len(reply.Calls) == 0 || len(cp.Outputs) > len(reply.Calls) {
			return TurnResult{}, ErrInvalid
		}
		// Recheck the live host definitions without normalizing or rebinding
		// the proposal. A settled prefix is never dispatched a second time.
		if err := cp.Plan.Validate(reply.Calls); err != nil {
			return TurnResult{}, err
		}
		for i, out := range cp.Outputs {
			if out.CallID != reply.Calls[i].CallID || !json.Valid(out.Data) {
				return TurnResult{}, ErrInvalid
			}
		}
		for i, c := range cp.Plan.Calls {
			if i < len(cp.Outputs) || cp.Plan.Feedback != nil && cp.Plan.Feedback[i].CallID != "" {
				continue
			}
			if !slices.Contains(cp.Loaded, c.Tool) {
				return TurnResult{}, ErrDenied
			}
			if err := ValidateToolArgs(defs[c.Tool], c.Args); err != nil {
				return TurnResult{}, err
			}
		}
		for len(cp.Outputs) < len(reply.Calls) {
			if err := ctx.Err(); err != nil {
				return TurnResult{}, err
			}
			group, rejected := cp.Plan.Group(len(cp.Outputs))
			if rejected.CallID != "" {
				cp.Outputs = append(cp.Outputs, rejected)
			} else {
				outputs, err := a.nextToolGroup(ctx, cp.Plan, group, &cp.Loaded, func() error { return persist(true) })
				if err != nil {
					return TurnResult{}, err
				}
				cp.Outputs = append(cp.Outputs, outputs...)
			}
			if err := persist(false); err != nil {
				return TurnResult{}, err
			}
		}
		// All groups from the same reply share one allowance. The settled
		// receipts have already been checkpointed, even if no preview fits.
		next, err := reply.ContinueWithPreviews(cp.Outputs, window, nil)
		if err != nil {
			return TurnResult{}, err
		}
		// Continue emits the proposal and its results in declaration order.
		// Only the detached model view may contain projected result bodies.
		delta := cloneMessages(next.Messages[len(cp.Messages):])
		for i, out := range cp.Outputs {
			m := &delta[i+1]
			m.Text = string(out.Data)
			m.Parts[0].Text, m.Parts[0].Failed = m.Text, out.Failed
		}
		cp.History.Messages = append(cp.History.Messages, delta...)
		cp.Files.Settle(cp.Plan.Calls, cp.Outputs)
		cp.Messages, cp.Pending, cp.Outputs, cp.Plan = next.Messages, nil, nil, nil
	}
}
