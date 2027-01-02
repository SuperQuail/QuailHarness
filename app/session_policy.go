package app

import (
	"context"
	"fmt"

	"github.com/superquail/quailharness/core"
)

// SessionPolicy selects a bounded configuration outside the store. A policy
// engine accepts option changes only through ChangeSession, never preassembled
// role/tool lists or a caller's assertion about model capabilities.
type SessionPolicy interface {
	SelectSession(context.Context, SessionIntent) (SessionSelection, error)
	// Reviewer samples the host's choice outside the store. The session
	// model itself is read with the tool call, including on dispatch rechecks.
	Reviewer() ReviewerSelection
	// ReviewerGuard validates a pinned override (or an explicit clear) before
	// the engine resolves credentials and commits the session change.
	ReviewerGuard(scope, pin string) (SessionGuard, error)
}

// ReviewerSelection distinguishes following a session from an unavailable
// manual choice. Its zero value never authorizes use of the chat model.
type ReviewerSelection struct {
	ModelID       string
	FollowSession bool
}

func (r ReviewerSelection) ForSession(modelID, override string) string {
	if override != "" {
		return override
	}
	if r.FollowSession {
		return modelID
	}
	return r.ModelID
}

// SessionGuard holds the selected version through the admission write. All
// credential and model lookups finish before acquisition.
type SessionGuard func() (release func(), err error)

// SessionChange is a partial edit. ModelID is the catalog choice, not a pin.
// A nil effort preserves the previous choice when supported. An explicit empty
// string resets it. Confirmed is supplied only by the trusted caller.
type SessionChange struct {
	WorkspaceID, SessionID, RunID, ModelID, ReferenceMode string
	Version                                               int64
	Mode                                                  core.AccessMode
	Confirmed                                             bool
	ReasoningEffort                                       *string
}

type SessionChangeReceipt struct {
	Session SessionInfo
	Run     RunModelReceipt
}

type SessionIntent struct {
	Scope, BotWorkspaceID string
	Ceiling               core.AccessMode
	Remote                bool
	Current               *SessionInfo // nil on admission, read from the store on edits
	Change                SessionChange
}

// Guard pins the settings version only for the commit, after all model and
// credential lookups. Neither the callback nor credentials are serialized.
type SessionSelection struct {
	Config SessionConfig
	Tools  bool
	Guard  SessionGuard
	// Public reasons for unavailable roles. These names grant no access
	// and are never offered as choices in the model tool schema.
	UnavailableRoles map[string]string
}

var ErrRunOptions = fmt.Errorf("%w: only model and reasoning effort may change during a run", core.ErrDenied)

// LimitAccess applies App's access ordering. Missing or invalid limits fail closed.
func LimitAccess(mode core.AccessMode, ceilings ...core.AccessMode) core.AccessMode {
	return limitMode(mode, ceilings...)
}

func (e *Engine) selectSession(ctx context.Context, in SessionIntent) (SessionSelection, error) {
	in.Ceiling = narrowMode(e.cfg.Mode, in.Ceiling)
	_, in.Remote = e.cfg.Runner.(fixedRunner)
	if in.Remote || in.BotWorkspaceID != "" {
		in.Ceiling = limitMode(in.Ceiling, core.WorkspaceWrite)
	}
	plan, err := e.cfg.SessionPolicy.SelectSession(ctx, in)
	if err != nil {
		return SessionSelection{}, err
	}
	c := &plan.Config
	if !core.ValidMode(c.Mode) || limitMode(in.Ceiling, c.Mode) != c.Mode || c.ModelID == "" {
		return SessionSelection{}, core.ErrDenied
	}
	if in.Change.RunID != "" {
		return plan, nil
	}
	if !c.Toolset.IsSet() {
		return SessionSelection{}, core.ErrDenied
	}
	if err := e.clampSession(c); err != nil {
		return SessionSelection{}, err
	}
	return plan, nil
}

func (e *Engine) newSessionSelection(ctx context.Context, c SessionConfig, botWorkspace string) (SessionSelection, error) {
	if e.cfg.SessionPolicy == nil {
		d, err := e.sessionDefaults(ctx, c.Scope)
		return SessionSelection{Config: d}, err
	}
	if c.Mode != "" && !core.ValidMode(c.Mode) {
		return SessionSelection{}, core.ErrInvalid
	}
	plan, err := e.selectSession(ctx, SessionIntent{Scope: c.Scope, Ceiling: c.Mode, BotWorkspaceID: botWorkspace})
	if err != nil {
		return SessionSelection{}, err
	}
	d := plan.Config
	// Explicit SDK inputs may narrow the selected tools, but cannot replace
	// the policy's model, role set, reference choice or reasoning capability.
	if c.ModelID != "" && c.ModelID != d.ModelID || c.ReferenceMode != "" && c.ReferenceMode != d.ReferenceMode ||
		c.ReasoningEffort != "" && c.ReasoningEffort != d.ReasoningEffort || len(c.Delegates) != 0 {
		return SessionSelection{}, core.ErrDenied
	}
	if c.Toolset.IsSet() || c.MainToolset.IsSet() {
		allowed, err := choose(sortedRefs(e.defs), d.Toolset, nil)
		if err != nil {
			return SessionSelection{}, err
		}
		allowed, err = choose(allowed, c.Toolset, nil)
		if err != nil {
			return SessionSelection{}, err
		}
		if _, err = choose(allowed, c.MainToolset, nil); err != nil {
			return SessionSelection{}, err
		}
	}
	return plan, nil
}

func mutateSession[T any](ctx context.Context, e *Engine, guard SessionGuard, kind string, input any, opts []Option, fn func(Transaction, Option) (T, error)) (T, error) {
	if guard != nil {
		release, err := guard()
		if err != nil {
			var zero T
			return zero, err
		}
		defer release()
	}
	return mutate(ctx, e, kind, input, opts, fn)
}

// ChangeSession checks authoritative state before resolving models. Both
// mutation paths repeat the scope, dispatch, version and work checks in Store.
func (e *Engine) ChangeSession(ctx context.Context, q SessionChange) (SessionChangeReceipt, error) {
	var out SessionChangeReceipt
	if e.cfg.SessionPolicy == nil || ctx.Value(childIdentity{}) != nil {
		return out, core.ErrDenied
	}
	if q.RunID != "" && (q.Mode != "" || q.ReferenceMode != "" || q.Confirmed) {
		return out, ErrRunOptions
	}
	if q.WorkspaceID == "" || q.SessionID == "" || q.Version < 1 || q.RunID != "" && q.ModelID == "" ||
		q.Mode != "" && !core.ValidMode(q.Mode) || q.ModelID == "" && q.Mode == "" && q.ReferenceMode == "" && q.ReasoningEffort == nil {
		return out, core.ErrInvalid
	}
	s, err := e.Sessions().Get(ctx, q.SessionID)
	if err != nil {
		return out, err
	}
	if s.HistoryOnly {
		return out, ErrHistoryOnly
	}
	if s.Scope != q.WorkspaceID {
		return out, core.ErrDenied
	}
	if s.Version != q.Version {
		return out, core.ErrConflict
	}
	current := s.SessionInfo
	plan, err := e.selectSession(ctx, SessionIntent{Scope: s.Scope, Current: &current, Change: q})
	if err != nil {
		return out, err
	}
	if q.RunID == "" {
		_, err = s.setOptions(ctx, plan, Expect(q.Version))
	} else {
		out.Run, err = s.setRunModel(ctx, RunModelOptions{RunID: q.RunID, ModelID: plan.Config.ModelID, ReasoningEffort: plan.Config.ReasoningEffort, Tools: plan.Tools}, plan, Expect(q.Version))
	}
	if err != nil {
		return SessionChangeReceipt{}, err
	}
	out.Session = s.SessionInfo
	return out, nil
}
