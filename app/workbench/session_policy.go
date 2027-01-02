package workbench

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

//go:embed role_prompts.json
var rolePromptJSON []byte

var rolePrompts = func() map[string]string {
	var prompts map[string]string
	if err := json.Unmarshal(rolePromptJSON, &prompts); err != nil {
		panic(err)
	}
	return prompts
}()

// BuiltinRolePrompt shares the desktop editor's defaults with session admission.
func BuiltinRolePrompt(id string) string { return rolePrompts[id] }

const (
	ReferenceFresh   = "从零会话"
	ReferenceProject = "独立会话"
	ReferenceHistory = "项目连续"
)

func KnownReference(mode string) bool {
	return mode == ReferenceFresh || mode == ReferenceProject || mode == ReferenceHistory
}

type SessionRole struct {
	ID, Name, When, Prompt, Model string
	ReasoningEffort               *string
	Limit                         core.AccessMode
	Delegate                      bool
}

// SessionPolicy is a trusted capability bundle. Snapshot returns a detached
// view. A Manager binds its own workspace before opening each engine.
type SessionPolicy struct {
	Ceiling   core.AccessMode
	Workspace Workspace
	Snapshot  func() SessionSettings
	Fallback  func() (id, label string, model core.LanguageModel)
	Demo      bool
	// AuthorizeModel receives an exact, host-resolved route before credentials are read.
	AuthorizeModel func(string) error
}

func (p SessionPolicy) fallback() (string, string, core.LanguageModel) {
	if p.Fallback == nil {
		return "", "", nil
	}
	return p.Fallback()
}

func (p SessionPolicy) EngineConfig() app.Config {
	id, _, _ := p.fallback()
	return app.Config{
		ModelID: id, Models: p, SessionPolicy: p,
		Mode: p.Ceiling, Toolset: historyTools(p.Ceiling).With(toolset.Delegation, toolset.ChildReport, toolset.Todo, toolset.Questions),
	}
}

func (p SessionPolicy) Reviewer() app.ReviewerSelection {
	return p.Catalog(p.snapshot()).Approval
}

func bindSessionPolicy(cfg *app.Config, w Workspace) {
	if w.Host != "" {
		cfg.Mode = app.LimitAccess(cfg.Mode, core.WorkspaceWrite)
	}
	if policy, ok := cfg.SessionPolicy.(SessionPolicy); ok {
		policy.Workspace = w
		cfg.SessionPolicy = policy
	}
}

// ChangeSession verifies the supplied engine against the registered slot.
// Looking up a target here never starts a runner or dials a remote host.
func (m *Manager) ChangeSession(ctx context.Context, e *app.Engine, q app.SessionChange) (app.SessionChangeReceipt, error) {
	if err := m.begin(ctx); err != nil {
		return app.SessionChangeReceipt{}, err
	}
	defer m.active.Done()
	m.mu.Lock()
	s := m.slots[q.WorkspaceID]
	m.mu.Unlock()
	if s == nil || e == nil {
		return app.SessionChangeReceipt{}, core.ErrDenied
	}
	s.mu.RLock()
	bound := s.engine == e
	s.mu.RUnlock()
	if !bound {
		return app.SessionChangeReceipt{}, core.ErrDenied
	}
	return e.ChangeSession(ctx, q)
}

func ProjectTools(mode core.AccessMode) toolset.Set {
	switch mode {
	case core.WorkspaceWrite, core.AutoApprove, core.FullAccess:
		return toolset.Coding().With(toolset.Jobs, toolset.ResultRead, toolset.FileOps, toolset.Discovery)
	}
	return toolset.ReadOnly().With(toolset.ResultRead, toolset.Discovery)
}

func historyTools(mode core.AccessMode) toolset.Set {
	tools := ProjectTools(mode).With(toolset.MemoryRead)
	switch mode {
	case core.WorkspaceWrite, core.AutoApprove, core.FullAccess:
		return tools.With(toolset.MemoryWrite)
	}
	return tools
}

func (p SessionPolicy) ceiling(s SessionSettings) core.AccessMode {
	mode := p.Ceiling
	for _, role := range s.Roles {
		if role.ID == "main" && role.Limit != "" {
			mode = app.LimitAccess(mode, role.Limit)
		}
	}
	return mode
}

func (p SessionPolicy) BotMode() core.AccessMode {
	s := p.snapshot()
	return app.LimitAccess(p.ceiling(s), s.Permission, core.WorkspaceWrite)
}

func elevated(mode core.AccessMode) bool { return mode == core.AutoApprove || mode == core.FullAccess }

// CheckDefault permits unrelated edits on a restricted host without erasing a
// previously confirmed default. Credentials may be installed by this very save.
func (p SessionPolicy) CheckDefault(current core.AccessMode, next SessionSettings, confirmed bool) error {
	if !elevated(next.Permission) || next.Permission == current {
		return nil
	}
	if !confirmed || app.LimitAccess(p.ceiling(next), next.Permission) != next.Permission {
		return core.ErrDenied
	}
	if next.Permission == core.AutoApprove {
		if reviewer := p.Catalog(next).Approval; !reviewer.FollowSession && reviewer.ModelID == "" {
			return ErrApprovalModel
		}
	}
	return nil
}

func (p SessionPolicy) localScope(scope string) bool {
	return p.Workspace.Host == "" && (p.Workspace.ID == "" || p.Workspace.ID == scope)
}

// Clearing an override restores the current workbench choice.
func (p SessionPolicy) ReviewerGuard(scope, pin string) (app.SessionGuard, error) {
	if !p.localScope(scope) {
		return nil, core.ErrDenied
	}
	s := p.snapshot()
	if pin != "" && p.Catalog(s).ID(pin) == "" {
		return nil, ErrApprovalModel
	}
	return func() (func(), error) { return p.guard(s) }, nil
}

func (p SessionPolicy) checkReviewer(ctx context.Context, s SessionSettings, models ModelCatalog, modelID, override string) error {
	pin := models.Approval.ForSession(modelID, override)
	if pin == "" || p.Demo {
		return ErrApprovalModel
	}
	// App resolves and validates the selected chat route before every create,
	// idle edit or live switch. Do not read its credentials twice.
	if pin == modelID {
		return nil
	}
	if _, err := p.resolve(ctx, s, models, pin); err != nil {
		return fmt.Errorf("%w: %w", ErrApprovalModel, err)
	}
	return nil
}

// SelectSession shares one catalog, reference policy and grant calculation
// across manual admission, Bot dispatch, idle edits and live switches.
func (p SessionPolicy) SelectSession(ctx context.Context, in app.SessionIntent) (app.SessionSelection, error) {
	var out app.SessionSelection
	if err := ctx.Err(); err != nil {
		return out, err
	}
	w := p.Workspace
	if in.BotWorkspaceID != "" && w.ID != "" && (w.ID != in.BotWorkspaceID || w.ProjectID != in.Scope) {
		return out, core.ErrDenied
	}
	local := !in.Remote && p.localScope(in.Scope) && in.BotWorkspaceID == ""
	if in.Current != nil && !local {
		return out, core.ErrDenied
	}
	s := p.snapshot()
	models := p.Catalog(s)
	ceiling := app.LimitAccess(p.ceiling(s), in.Ceiling)
	if !local {
		ceiling = app.LimitAccess(ceiling, core.WorkspaceWrite)
	}
	cfg := app.SessionConfig{Mode: app.LimitAccess(ceiling, s.Permission), ModelID: models.Selected,
		ReferenceMode: s.ReferenceMode, ReasoningEffort: models.Effort(models.Selected, s.ReasoningEffort), Toolset: toolset.None()}
	var reviewer string
	q := in.Change
	if current := in.Current; current != nil {
		cfg.Mode, cfg.ModelID, cfg.ReferenceMode = current.AccessMode, current.ModelID, current.ReferenceMode
		reviewer = current.ApprovalModelID
		if q.ModelID != "" {
			if p.Demo {
				return out, core.ErrDenied
			}
			cfg.ModelID = models.Pins[q.ModelID]
		}
		if _, ok := models.routes[cfg.ModelID]; !ok {
			return out, ErrModelRoute
		}
		if q.ReferenceMode != "" {
			cfg.ReferenceMode = q.ReferenceMode
		}
		if q.Mode != "" {
			if q.Mode != cfg.Mode && elevated(q.Mode) && !q.Confirmed {
				return out, core.ErrDenied
			}
			cfg.Mode = q.Mode
		}
		if app.LimitAccess(ceiling, cfg.Mode) != cfg.Mode {
			return out, core.ErrDenied
		}
		cfg.ReasoningEffort = models.Effort(cfg.ModelID, current.ReasoningEffort)
		if q.ReasoningEffort != nil {
			if models.Effort(cfg.ModelID, *q.ReasoningEffort) != *q.ReasoningEffort {
				return out, app.ErrModelEffort
			}
			cfg.ReasoningEffort = *q.ReasoningEffort
		} else if q.RunID != "" && cfg.ReasoningEffort != current.ReasoningEffort {
			return out, app.ErrModelEffort
		}
	}
	if cfg.ModelID == "" {
		return out, ErrNoModel
	}
	if p.AuthorizeModel != nil {
		if err := p.AuthorizeModel(cfg.ModelID); err != nil {
			return out, err
		}
	}
	if !KnownReference(cfg.ReferenceMode) {
		return out, core.ErrInvalid
	}
	if cfg.Mode == core.AutoApprove {
		if err := p.checkReviewer(ctx, s, models, cfg.ModelID, reviewer); err != nil {
			return out, err
		}
	}
	out.Tools = models.routes[cfg.ModelID].Tools
	// A live switch validates model capability only. Never rebuild the frozen
	// role list or read credentials for a newly configured child in this path.
	if q.RunID == "" && cfg.ReferenceMode != ReferenceFresh && out.Tools {
		cfg.Toolset = ProjectTools(cfg.Mode)
		if cfg.ReferenceMode == ReferenceHistory {
			cfg.Toolset = historyTools(cfg.Mode)
		}
		if in.BotWorkspaceID == "" && in.Scope != "" && (w.ID == "" || w.ID == in.Scope) {
			cfg.Toolset = cfg.Toolset.With(toolset.Todo, toolset.Questions)
		}
		cfg.Delegates, out.UnavailableRoles = p.delegates(ctx, s, models, cfg)
		if len(cfg.Delegates) != 0 {
			cfg.Toolset = cfg.Toolset.With(toolset.Delegation, toolset.ChildReport)
		}
	}
	out.Config = cfg
	out.Guard = func() (func(), error) { return p.guard(s) }
	return out, nil
}

func (p SessionPolicy) delegates(ctx context.Context, s SessionSettings, models ModelCatalog, cfg app.SessionConfig) ([]app.Delegate, map[string]string) {
	used := map[string]bool{"default": true, "main": true, "reviewer": true, "researcher": true}
	unavailable := map[string]string{}
	var delegates []app.Delegate
	for _, role := range s.Roles {
		if role.ID == "main" {
			continue
		}
		d := role.delegate()
		if used[d.Name] {
			d.Name += "-" + role.ID
		}
		if d.Name == "" || used[d.Name] {
			continue
		}
		used[d.Name] = true
		// Empty bindings follow the parent's current model at spawn time.
		d.Mode, d.Toolset = cfg.Mode, toolset.None()
		if role.Limit != "" {
			d.Mode = app.LimitAccess(d.Mode, role.Limit)
		}
		tools := true
		if role.Model != "" {
			pin := models.Pins[role.Model]
			if pin == "" {
				unavailable[d.Name] = "model_missing"
				if s.DisabledPins[role.Model] != "" {
					unavailable[d.Name] = "model_disabled"
				}
				continue
			}
			tools = models.routes[pin].Tools
			if !p.Demo {
				model, err := p.resolve(ctx, s, models, pin)
				if err != nil {
					unavailable[d.Name] = "denied"
					continue
				}
				tools = app.ModelAllowsTools(model, tools)
				d.ModelID = pin
			}
		}
		if tools {
			d.Toolset = ProjectTools(d.Mode).With(toolset.ChildReport)
			if role.Delegate {
				d.Toolset = d.Toolset.With(toolset.Delegation)
			}
		}
		delegates = append(delegates, d)
	}
	return delegates, unavailable
}

// The adapter leaves built-in fields empty only when they still match the
// localized defaults. Custom fields remain in their author's language.
func (role SessionRole) delegate() app.Delegate {
	d := app.Delegate{Name: role.Name, When: role.When, Prompt: role.Prompt, ReasoningEffort: role.ReasoningEffort}
	var builtin app.Delegate
	switch role.ID {
	case "dev":
		builtin = app.Delegate{Name: "developer", When: "Implement and verify changes."}
	case "review":
		builtin = app.Delegate{Name: "code-review", When: "Review changes for regressions."}
	case "research":
		builtin = app.Delegate{Name: "research", When: "Research and verify sources."}
	}
	if d.Name == "" {
		d.Name = builtin.Name
	}
	if d.When == "" {
		d.When = builtin.When
	}
	if d.Prompt == "" {
		d.Prompt = BuiltinRolePrompt(role.ID)
	}
	if d.When == "" {
		d.When = "Handle tasks assigned to this role."
	}
	return d
}
