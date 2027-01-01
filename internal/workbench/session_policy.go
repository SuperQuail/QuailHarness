package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

// Translate persisted UI fields at the boundary. App has no settings dependency.
func accessMode(name string) core.AccessMode {
	switch name {
	case settings.PermissionReadOnly:
		return core.ReadOnly
	case settings.PermissionReadWrite:
		return core.WorkspaceWrite
	case settings.PermissionAuto:
		return core.AutoApprove
	case settings.PermissionFull:
		return core.FullAccess
	}
	return ""
}

func permissionName(mode core.AccessMode) string {
	switch mode {
	case core.ReadOnly:
		return settings.PermissionReadOnly
	case core.WorkspaceWrite:
		return settings.PermissionReadWrite
	case core.AutoApprove:
		return settings.PermissionAuto
	case core.FullAccess:
		return settings.PermissionFull
	}
	return ""
}

func limited(ceiling core.AccessMode, permission string) core.AccessMode {
	return app.LimitAccess(ceiling, accessMode(permission))
}

func routeID(id, provider, protocol, endpoint, request string, tools bool, routing ...string) string {
	return catalog.RouteID(id, provider, protocol, endpoint, request, tools, routing...)
}

func catalogSettings(c settings.Catalog) catalog.SessionSettings {
	s := catalog.SessionSettings{DefaultModel: c.DefaultModel, ApprovalModel: c.ApprovalModel, DisabledPins: map[string]string{}}
	for _, p := range c.Providers {
		for _, model := range p.Models {
			if model.Kind != settings.KindChat {
				continue
			}
			if !p.Enabled || !model.Enabled {
				s.DisabledPins[model.ID] = routeID(model.ID, p.ID, p.Protocol, p.URL, model.Request, model.Tools, p.Preset, model.Route)
				continue
			}
			r := catalog.ModelRoute{ID: model.ID, Provider: p.ID, Protocol: p.Protocol, Endpoint: p.URL,
				Preset: p.Preset, Request: model.Request, Route: model.Route, Tools: model.Tools, Label: model.Name}
			if model.Reasoning {
				r.Levels = model.ReasoningLevels
			}
			s.Models = append(s.Models, r)
		}
	}
	return s
}

func policySettings(doc settings.Document) catalog.SessionSettings {
	s := catalogSettings(doc.Catalog)
	prefs := doc.Preferences
	s.Permission, s.ReferenceMode, s.ReasoningEffort = accessMode(prefs.Permission), prefs.Mode, prefs.ReasoningEffort
	builtins := settings.BuiltInRoles()
	for _, a := range prefs.Roles {
		r := catalog.SessionRole{ID: a.ID, Name: a.Name, When: a.Job, Prompt: a.Prompt, Model: a.Model, ReasoningEffort: a.ReasoningEffort, Delegate: a.Delegate}
		if a.Limit != "" {
			r.Limit = limited(core.FullAccess, a.Limit)
		}
		for _, original := range builtins {
			if original.ID != a.ID {
				continue
			}
			if a.Name == original.Name {
				r.Name = ""
			}
			if a.Job == original.Job {
				r.When = ""
			}
			if a.Prompt == original.Prompt {
				r.Prompt = ""
			}
		}
		s.Roles = append(s.Roles, r)
	}
	return s
}

func (h *host) sessionSnapshot() catalog.SessionSettings { return h.checkedSnapshot(nil) }

func (h *host) checkedSnapshot(check func(string) error) catalog.SessionSettings {
	store := h.store()
	if store == nil {
		return catalog.SessionSettings{Permission: core.WorkspaceWrite, ReferenceMode: settings.ModeProject}
	}
	snap := store.Snapshot()
	s := policySettings(snap.Document)
	s.Version, s.Credentials = snap.Version, store.Secret
	s.Resolve = func(ctx context.Context, id string, credentials catalog.CredentialLookup) (core.LanguageModel, error) {
		if check != nil {
			pin := h.catalog(snap.Document.Catalog).pins[id]
			return store.ResolveCheckedModel(ctx, snap, id, credentials, func() error {
				if h.store() != store || store.Snapshot().Version != snap.Version {
					return errSSHOutbound
				}
				return check(pin)
			})
		}
		return store.ResolveSnapshotModel(ctx, snap, id, credentials)
	}
	s.LockVersion = func(version int64) (func(), error) {
		h.mu.RLock()
		if h.settings != store {
			h.mu.RUnlock()
			return nil, settings.ErrConflict
		}
		unlock, err := store.LockVersion(version)
		if err != nil {
			h.mu.RUnlock()
			return nil, err
		}
		return func() { unlock(); h.mu.RUnlock() }, nil
	}
	return s
}

func (h *host) policy() catalog.SessionPolicy {
	return catalog.SessionPolicy{Ceiling: h.mode, Snapshot: h.sessionSnapshot, Demo: h.demo,
		Fallback: func() (string, string, core.LanguageModel) { return h.fallbackID, h.label, h.fallback }}
}

func (h *host) engineConfig() app.Config            { return h.policy().EngineConfig() }
func (h *host) sessionMode() core.AccessMode        { return h.policy().BotMode() }
func projectTools(mode core.AccessMode) toolset.Set { return catalog.ProjectTools(mode) }

// Standalone host adapters can preview the same selection as a bound engine.
func (h *host) sessionDefaults(ctx context.Context, scope string) (app.SessionConfig, error) {
	p := h.policy()
	in := app.SessionIntent{Scope: scope, Ceiling: h.mode}
	if h.manager != nil {
		w, err := h.manager.Workspace(ctx, scope)
		p.Workspace, in.Remote = w, err != nil
	}
	plan, err := p.SelectSession(ctx, in)
	return plan.Config, modelError(err)
}

// Display-only projection. Emit a catalog ID only for the exact pinned route.
type modelCatalog struct {
	catalog.ModelCatalog
	selected string
	pins     map[string]string
	demo     bool
}

func (h *host) catalog(c settings.Catalog) modelCatalog {
	m := h.policy().Catalog(catalogSettings(c))
	return modelCatalog{ModelCatalog: m, selected: m.Selected, pins: m.Pins, demo: h.demo}
}

func (h *host) models() modelCatalog {
	if store := h.store(); store != nil {
		return h.catalog(store.Snapshot().Document.Catalog)
	}
	return h.catalog(settings.Catalog{})
}

func (m modelCatalog) effort(pin, level string) string { return m.Effort(pin, level) }
func (m modelCatalog) frontendID(pin string) string    { return m.ID(pin) }
func (m modelCatalog) label(pin string) string {
	if m.demo {
		return demoLabel
	}
	if pin == "" {
		return unconfiguredLabel
	}
	if label := m.Label(pin); label != "" {
		return label
	}
	return "模型不可用"
}

func modelError(err error) error {
	switch {
	case errors.Is(err, catalog.ErrApprovalModel):
		return err
	case errors.Is(err, catalog.ErrNoModel):
		return settings.ErrNotConfigured
	case errors.Is(err, catalog.ErrModelRoute):
		return settings.ErrModelNotFound
	default:
		return err
	}
}

type hostModels struct{ h *host }

func (m hostModels) ResolveModel(ctx context.Context, pin string) (core.LanguageModel, error) {
	model, err := m.h.policy().ResolveModel(ctx, pin)
	return model, modelError(err)
}

// Stored global turns have no provider identity.
// Only replay a contiguous suffix of turns sent to this route since
// startup, within the Bot's own history window.
type botChat struct {
	modelMu sync.Mutex
	*host
	pin       string
	history   []botExchange
	candidate botExchange
}

func (b *botChat) Generate(ctx context.Context, req core.Request) (core.Reply, error) {
	b.modelMu.Lock()
	defer b.modelMu.Unlock()
	model, req, err := b.prepare(ctx, req)
	if err != nil {
		return core.Reply{}, err
	}
	reply, err := model.Generate(ctx, req)
	if err == nil && ctx.Err() == nil && len(reply.Calls) == 0 {
		b.remember(json.RawMessage(reply.Text))
	}
	return reply, err
}
