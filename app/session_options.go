package app

import (
	"context"
	"fmt"
	"slices"

	"github.com/superquail/quailharness/core"
)

func supportsEffort(model core.LanguageModel, level string) bool {
	m, ok := model.(interface{ SupportsReasoningEffort(string) bool })
	return level == "" || ok && m.SupportsReasoningEffort(level)
}

// ModelAllowsTools intersects an explicit catalog grant with any narrower
// declaration on the resolved model. A resolver cannot widen the catalog.
func ModelAllowsTools(model core.LanguageModel, granted bool) bool {
	return granted && core.SupportsTools(model)
}

func (e *Engine) validateSessionModel(ctx context.Context, id string, c SessionConfig) error {
	model, err := e.resolveModel(ctx, id)
	if err != nil {
		return err
	}
	if !supportsEffort(model, c.ReasoningEffort) {
		return ErrModelEffort
	}
	if e.cfg.SessionPolicy != nil && len(c.Toolset.Names()) > 0 && !ModelAllowsTools(model, true) {
		return ErrModelTools
	}
	return nil
}

// Both idle options and a live model change are restricted to ordinary local
// sessions. Check the binding again in the transaction that writes the change.
func (s *Session) optionsSession(tx Reader, o Option) (sessionRow, error) {
	row, err := s.e.executableSession(tx, s.ID)
	if err != nil {
		return sessionRow{}, err
	}
	if row.ID != s.ID || row.Scope != s.Scope || !row.InternalHistory || row.Temporary {
		return sessionRow{}, core.ErrDenied
	}
	if err := requireVersion(o, row.Version); err != nil {
		return sessionRow{}, err
	}
	// A dispatch receipt is authoritative even if a Bot chose the same
	// scope as a user session or its item is hidden from the current UI.
	err = visitRows(tx, "bot_dispatch", func(_ string, b struct{ Run Run }) error {
		if b.Run.SessionID == row.ID {
			return core.ErrDenied
		}
		return nil
	})
	return row, err
}

func (s *Session) idleOptionsSession(tx Reader, o Option) (sessionRow, error) {
	row, err := s.optionsSession(tx, o)
	if err != nil {
		return sessionRow{}, err
	}
	if reason, err := sessionWork(tx, deletionHeader{ID: row.ID, Scope: row.Scope, Busy: row.Busy}); err != nil {
		return sessionRow{}, err
	} else if reason != "" {
		return sessionRow{}, fmt.Errorf("%w: %s", core.ErrBusy, reason)
	}
	return row, nil
}

// SetOptions replaces an idle local session's resolved model, reference mode,
// access ceiling, tools and inline delegates. The trusted host supplies the
// complete selection, including an explicit tool set and an expected version.
// It cannot reassign the session, its transcript, budget or reviewer override.
func (s *Session) SetOptions(ctx context.Context, c SessionConfig, opts ...Option) (Receipt, error) {
	if s.e.cfg.SessionPolicy != nil {
		return Receipt{}, core.ErrDenied
	}
	return s.setOptions(ctx, SessionSelection{Config: c}, opts...)
}

func (s *Session) setOptions(ctx context.Context, selection SessionSelection, opts ...Option) (Receipt, error) {
	c := selection.Config
	if s.HistoryOnly {
		return Receipt{}, ErrHistoryOnly
	}
	if _, remote := s.e.cfg.Runner.(fixedRunner); remote || ctx.Value(childIdentity{}) != nil {
		return Receipt{}, core.ErrDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Scope == "" || !core.ValidMode(c.Mode) || !c.Toolset.IsSet() || c.ModelID == "" ||
		c.ID != "" || c.Scope != "" || c.Title != "" || c.Temporary || c.Budget != (Budget{}) || c.Prompt != (TemplateRef{}) {
		return Receipt{}, core.ErrInvalid
	}
	if limitMode(s.e.cfg.Mode, c.Mode) != c.Mode {
		return Receipt{}, core.ErrDenied
	}
	allowed, err := choose(sortedRefs(s.e.defs), c.Toolset, nil)
	if err != nil {
		return Receipt{}, err
	}
	main, err := choose(allowed, c.MainToolset, nil)
	if err != nil {
		return Receipt{}, err
	}
	for _, d := range c.Delegates {
		if d.ProfileID != "" || d.Mode != "" && limitMode(c.Mode, d.Mode) != d.Mode {
			return Receipt{}, core.ErrDenied
		}
	}
	// Resolving a model may consult a host or credentials. Never do it while
	// holding the store transaction.
	if err := s.e.validateSessionModel(ctx, c.ModelID, c); err != nil {
		return Receipt{}, err
	}
	rec, err := mutateSession(ctx, s.e, selection.Guard, "session.options", []any{s.ID, s.Scope, c}, opts, func(tx Transaction, o Option) (Receipt, error) {
		row, err := s.idleOptionsSession(tx, o)
		if err != nil {
			return Receipt{}, err
		}
		mode, err := scopedMode(tx, row.Scope, c.Mode)
		if err != nil {
			return Receipt{}, err
		}
		if mode != c.Mode {
			return Receipt{}, core.ErrDenied
		}
		// Recomputing a policy preset must not add checklist grants to an
		// existing selection. A tool-free session can still enter a tool-capable
		// model or reference mode explicitly. Main may share Allowed's backing array.
		if s.e.cfg.SessionPolicy != nil && (len(row.Allowed) > 0 || row.ModelID == c.ModelID && row.ReferenceMode == c.ReferenceMode) {
			retain := func(next, prior []core.ToolRef) []core.ToolRef {
				return slices.DeleteFunc(slices.Clone(next), func(ref core.ToolRef) bool {
					return isTodo(ref.Name) && !hasRef(prior, ref)
				})
			}
			allowed = retain(allowed, row.Allowed)
			main = retain(main, row.Main)
		}
		roles, err := s.e.roles(tx, allowed, c.Delegates)
		if err != nil {
			return Receipt{}, err
		}
		if row.ModelID != c.ModelID {
			row.ContextAnchor = nil
		}
		// With no recorded reference choice, a tool-free session may be
		// conversation-only. A model or permission change cannot grant tools
		// until the host also supplies an explicit reference mode.
		if row.ReferenceMode != "" || c.ReferenceMode != "" || len(row.Allowed) > 0 {
			row.Allowed, row.Main, row.Roles = allowed, main, roles
			row.UnavailableRoles = selection.UnavailableRoles
		}
		row.ModelID, row.AccessMode, row.ReferenceMode = c.ModelID, c.Mode, c.ReferenceMode
		row.ReasoningEffort = c.ReasoningEffort
		row.Version++
		return receipt(row.ID, "Applied", row.Version), put(tx, "sessions", row.ID, row)
	})
	if err == nil && rec.Version > s.Version {
		if s.ModelID != c.ModelID {
			s.ContextTokens = 0
		}
		s.ModelID, s.AccessMode, s.ReferenceMode = c.ModelID, c.Mode, c.ReferenceMode
		s.ReasoningEffort = c.ReasoningEffort
		s.Version = rec.Version
	}
	return rec, err
}
