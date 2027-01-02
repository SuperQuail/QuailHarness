package workbench

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

var (
	ErrNoModel       = errors.New("workbench: no default model configured")
	ErrModelRoute    = errors.New("workbench: unknown or changed model route")
	ErrApprovalModel = fmt.Errorf("%w: approval model unavailable", core.ErrDenied)
)

// ModelRoute is an enabled chat entry. Labels and reasoning levels are not
// part of the destination, and must never make a disabled entry selectable.
type ModelRoute struct {
	ID, Provider, Protocol, Endpoint, Request, Preset, Route, Label string
	Tools                                                           bool
	Levels                                                          []string
}

// CredentialLookup is scoped to the provider, protocol and endpoint. The
// resolver owns credential use. Snapshots and session records contain no keys.
type CredentialLookup func(provider, protocol, endpoint string) (string, error)

type SessionSettings struct {
	Version                                                     int64
	Permission                                                  core.AccessMode
	ReferenceMode, ReasoningEffort, DefaultModel, ApprovalModel string
	Models                                                      []ModelRoute
	DisabledPins                                                map[string]string
	Roles                                                       []SessionRole
	Resolve                                                     func(context.Context, string, CredentialLookup) (core.LanguageModel, error) `json:"-"`
	Credentials                                                 CredentialLookup                                                            `json:"-"`
	// Mutable sources hold this version until release. Immutable snapshots
	// need no lock. All model construction happens before taking the guard.
	LockVersion func(int64) (release func(), err error) `json:"-"`
}

// RouteID preserves the route format of existing sessions across restarts.
func RouteID(id, provider, protocol, endpoint, request string, tools bool, routing ...string) string {
	fields := []string{provider, protocol, endpoint, request, fmt.Sprint(tools)}
	for _, v := range routing {
		if v != "" {
			fields = append(fields, routing...)
			break
		}
	}
	return fmt.Sprintf("%s@%x", id, sha256.Sum256([]byte(fmt.Sprintf("%q", fields))))
}

type ModelCatalog struct {
	Selected string
	Approval app.ReviewerSelection
	Pins     map[string]string
	routes   map[string]ModelRoute
	demo     bool
}

func (p SessionPolicy) Catalog(s SessionSettings) ModelCatalog {
	id, label, _ := p.fallback()
	m := ModelCatalog{Selected: id, demo: p.Demo, Pins: make(map[string]string), routes: make(map[string]ModelRoute)}
	if id != "" {
		m.routes[id] = ModelRoute{Label: label, Tools: true}
	}
	for _, r := range s.Models {
		if r.ID == "" {
			continue
		}
		if previous, exists := m.Pins[r.ID]; exists {
			// An ambiguous ID is ineligible even if the resolver picks one.
			delete(m.routes, previous)
			m.Pins[r.ID] = ""
			continue
		}
		pin := RouteID(r.ID, r.Provider, r.Protocol, r.Endpoint, r.Request, r.Tools, r.Preset, r.Route)
		if r.Label == "" {
			r.Label = r.Request
		}
		m.Pins[r.ID], m.routes[pin] = pin, r
	}
	if !p.Demo {
		m.Approval = app.ReviewerSelection{ModelID: m.Pins[s.ApprovalModel], FollowSession: s.ApprovalModel == ""}
		if s.DefaultModel != "" {
			m.Selected = m.Pins[s.DefaultModel]
		}
	}
	return m
}

func (m ModelCatalog) Label(pin string) string { return m.routes[pin].Label }

func (m ModelCatalog) ID(pin string) string {
	if m.demo {
		return ""
	}
	return m.routes[pin].ID
}

func (m ModelCatalog) Effort(pin, level string) string {
	if !m.demo && slices.Contains(m.routes[pin].Levels, level) {
		return level
	}
	return ""
}

func (p SessionPolicy) snapshot() SessionSettings {
	if p.Snapshot == nil {
		return SessionSettings{}
	}
	return p.Snapshot()
}

func (p SessionPolicy) guard(s SessionSettings) (func(), error) {
	if s.LockVersion != nil {
		return s.LockVersion(s.Version)
	}
	if p.snapshot().Version != s.Version {
		return nil, core.ErrConflict
	}
	return func() {}, nil
}

func (p SessionPolicy) resolve(ctx context.Context, s SessionSettings, m ModelCatalog, pin string) (core.LanguageModel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.AuthorizeModel != nil {
		if err := p.AuthorizeModel(pin); err != nil {
			return nil, err
		}
	}
	if fallbackID, _, fallback := p.fallback(); p.Demo || fallback != nil && pin == fallbackID {
		if fallback == nil {
			return nil, ErrNoModel
		}
		return fallback, nil
	}
	if pin == "" {
		return nil, ErrNoModel
	}
	id := m.ID(pin)
	if id == "" || s.Resolve == nil {
		for _, disabled := range s.DisabledPins {
			if disabled == pin {
				return nil, fmt.Errorf("%w: %w", ErrModelRoute, app.ErrModelDisabled)
			}
		}
		return nil, fmt.Errorf("%w: %w", ErrModelRoute, app.ErrModelMissing)
	}
	model, err := s.Resolve(ctx, id, s.Credentials)
	if err == nil && model == nil {
		return nil, ErrModelRoute
	}
	// A managed pin must never fall through to App's unrelated stored models.
	if errors.Is(err, core.ErrNotFound) {
		return nil, ErrModelRoute
	}
	return model, err
}

// ResolveModel validates the persisted pin at each use, including reviews,
// delegated calls and restarted runs. Discard a raced credential lookup.
func (p SessionPolicy) ResolveModel(ctx context.Context, pin string) (core.LanguageModel, error) {
	s := p.snapshot()
	model, err := p.resolve(ctx, s, p.Catalog(s), pin)
	release, conflict := p.guard(s)
	if conflict != nil {
		return nil, conflict
	}
	release()
	return model, err
}
