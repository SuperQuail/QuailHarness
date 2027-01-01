package app

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// BotSession binds one immutable dispatch item to a fresh root run.
type BotSession struct {
	ItemID, Principal, SourceKey, WorkspaceID, Generation, Grant, Scope, Title, Text string
	Mode                                                                             core.AccessMode
	Budget                                                                           Budget
}

// StartBotSession combines the ordinary Create and Send admission writes. The
// independent receipt survives session deletion so reconciliation cannot revive it.
func (e *Engine) StartBotSession(ctx context.Context, in BotSession) (Run, error) {
	if in.ItemID == "" || in.SourceKey == "" || in.WorkspaceID == "" || strings.TrimSpace(in.Text) == "" || badBudget(in.Budget) || (in.Mode != core.ReadOnly && in.Mode != core.WorkspaceWrite) {
		return Run{}, core.ErrInvalid
	}
	key := "bot.send." + in.ItemID
	hash := digest(raw(in))
	type binding struct {
		Hash                                                 string
		Run                                                  Run
		Principal, SourceKey, WorkspaceID, Generation, Grant string
	}
	old, err := read[binding](ctx, e, "bot_dispatch", in.ItemID)
	if err == nil {
		if old.Hash != hash {
			return Run{}, core.ErrConflict
		}
		return old.Run, nil
	}
	if !errors.Is(err, core.ErrNotFound) {
		return Run{}, err
	}
	// Host settings shape only this new dispatch. The receipt above already
	// answered a replay, so replaying never reads the current policy again and
	// cannot start a second call or run.
	selection, err := e.newSessionSelection(ctx, SessionConfig{Scope: in.Scope, Mode: in.Mode}, in.WorkspaceID)
	defaults := selection.Config
	if err != nil {
		return Run{}, err
	}
	scope := in.Scope
	if scope == "" {
		scope = defaults.Scope
	}
	model := defaults.ModelID
	if model == "" {
		if model, err = e.sessionModel(ctx, scope); err != nil {
			return Run{}, err
		}
	}
	if err = e.validateSessionModel(ctx, model, defaults); err != nil {
		return Run{}, err
	}
	start := false
	r, err := mutateSession(ctx, e, selection.Guard, "run.send", in, []Option{Key(key)}, func(tx Transaction, _ Option) (Run, error) {
		if _, err := tx.Get("bot_dispatch", in.ItemID); !errors.Is(err, core.ErrNotFound) {
			if err != nil {
				return Run{}, err
			}
			return Run{}, core.ErrConflict
		}
		mode, err := scopedMode(tx, scope, narrowMode(e.cfg.Mode, in.Mode, defaults.Mode))
		if err != nil {
			return Run{}, err
		}
		// Host-created sessions can also have an independent workspace policy.
		if in.WorkspaceID != scope {
			mode, err = scopedMode(tx, in.WorkspaceID, mode)
			if err != nil {
				return Run{}, err
			}
		}
		if mode != in.Mode {
			return Run{}, core.ErrConflict
		}
		if mode == core.WorkspaceWrite {
			tasks, err := rows[taskRow](tx, "tasks")
			if err != nil {
				return Run{}, err
			}
			for _, t := range tasks {
				if t.Role != "" && !terminal(t.State) && t.Mode != core.ReadOnly {
					return Run{}, core.ErrBusy
				}
			}
		}
		available := sortedRefs(e.defs)
		allowed, err := choose(available, defaults.Toolset, nil)
		if err != nil {
			return Run{}, err
		}
		// A direct SDK dispatch may inherit the same engine as manual sessions.
		allowed = slices.DeleteFunc(allowed, func(ref core.ToolRef) bool { return isTodo(ref.Name) })
		mainSet, err := clampTools(defaults.MainToolset, allowed)
		if err != nil {
			return Run{}, err
		}
		main, err := choose(allowed, mainSet, nil)
		if err != nil {
			return Run{}, err
		}
		delegates := defaults.Delegates
		if len(delegates) > 0 {
			if !containsTool(allowed, "agent_spawn") {
				delegates = nil
			} else if delegates, err = clampDelegates(delegates, e.cfg.Mode, allowed); err != nil {
				return Run{}, err
			}
		}
		roles, err := e.roles(tx, allowed, delegates)
		if err != nil {
			return Run{}, err
		}
		run := runRow{Run: Run{ID: uid(), SessionID: uid(), TaskID: uid(), State: "Running", Version: 1}, ModelID: model, Limits: in.Budget, Started: now(), Key: key}
		run.Input = core.Message{ID: uid(), RunID: run.ID, Role: "user", Text: in.Text, Parts: []core.Part{{Kind: "text", Text: in.Text}}}
		x := sessionRow{SessionInfo: SessionInfo{ID: run.SessionID, Title: in.Title, Scope: scope, ModelID: model, AccessMode: mode, ReferenceMode: defaults.ReferenceMode, Version: 2}, Allowed: allowed, Main: main, Roles: roles, Budget: in.Budget, InternalHistory: e.cfg.History == nil, Busy: run.ID}
		t := taskRow{Started: run.Started, Task: Task{ID: run.TaskID, RunID: run.ID, Goal: in.Text, State: "Running", Version: 1}, SessionID: x.ID, Scope: x.Scope, ModelID: model, Mode: mode, Tools: x.Main, MaxSteps: e.cfg.MaxSteps, Role: "main", Attempt: 1}
		x.ReasoningEffort, t.ReasoningEffort = defaults.ReasoningEffort, defaults.ReasoningEffort
		x.UnavailableRoles = selection.UnavailableRoles
		if err = put(tx, incarnationBucket, x.ID, uid()); err != nil {
			return Run{}, err
		}
		if err = put(tx, "sessions", x.ID, x); err != nil {
			return Run{}, err
		}
		if err = put(tx, "tasks", t.ID, t); err != nil {
			return Run{}, err
		}
		if e.owner != nil {
			if err = put(tx, "run_owners", run.ID, e.owner.ID); err != nil {
				return Run{}, err
			}
		}
		if err = emit(tx, &run, Event{Kind: "run.started", TaskID: t.ID}); err != nil {
			return Run{}, err
		}
		if err = put(tx, "bot_dispatch", in.ItemID, binding{hash, run.Run, in.Principal, in.SourceKey, in.WorkspaceID, in.Generation, in.Grant}); err != nil {
			return Run{}, err
		}
		start = true
		return run.Run, nil
	})
	if err == nil && start {
		e.launch(r.TaskID)
	}
	return r, err
}
