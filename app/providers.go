package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Model resolvers can explain why a configured route cannot be used without
// exposing the destination, credentials or a raw provider error.
var (
	ErrModelDisabled = errors.New("app: model disabled")
	ErrModelMissing  = errors.New("app: model configuration missing")
)

// ModelDiscoverer is an optional capability of Config.Models. Discovery never
// selects a model. Return ErrUnsupported to use built-in discovery instead.
type ModelDiscoverer interface {
	DiscoverModels(context.Context, Provider) ([]core.ModelInfo, error)
}

func (s modelsService) SaveProvider(ctx context.Context, p Provider, opts ...Option) (Provider, error) {
	if p.Preset != "" {
		template, err := BuiltinProvider(p.Preset)
		if err != nil {
			return Provider{}, core.ErrInvalid
		}
		if p.ID == "" {
			p.ID = template.ID
		}
		if p.Name == "" {
			p.Name = template.Name
		}
		if p.Protocol == "" {
			p.Protocol = template.Protocol
		}
		if p.Endpoint == "" {
			p.Endpoint = template.Endpoint
		}
		if p.Endpoint == "" {
			return Provider{}, fmt.Errorf("%w: preset requires an endpoint", core.ErrInvalid)
		}
	}
	p.Name = strings.TrimSpace(p.Name)
	p.Protocol = strings.ToLower(strings.TrimSpace(p.Protocol))
	p.Endpoint = strings.TrimSpace(p.Endpoint)
	if p.Name == "" || p.Protocol == "" || strings.TrimSpace(p.ID) != p.ID {
		return Provider{}, core.ErrInvalid
	}
	if p.CheckPreset() != nil {
		return Provider{}, core.ErrInvalid
	}
	if p.Endpoint != "" {
		// Secrets belong in a credential provider, not in persisted URLs
		// or idempotency receipts.
		u, err := url.Parse(p.Endpoint)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return Provider{}, fmt.Errorf("%w: invalid provider endpoint", core.ErrInvalid)
		}
	}
	if _, err := core.NewModel(core.ModelConfig{Protocol: p.Protocol, Endpoint: p.Endpoint, RemoteID: "probe"}); err != nil {
		if !errors.Is(err, core.ErrUnsupported) || s.cfg.Models == nil {
			return Provider{}, err
		}
	}
	return mutate(ctx, s.Engine, "models.provider.save", p, opts, func(tx Transaction, _ Option) (Provider, error) {
		all, err := rows[Provider](tx, "providers")
		if err != nil {
			return Provider{}, err
		}
		for _, existing := range all {
			if existing.ID == p.ID && existing != p {
				if err := tx.Delete("provider_catalogs", p.ID); err != nil {
					return Provider{}, err
				}
			}
			if existing.Name == p.Name && existing.ID != p.ID {
				return Provider{}, fmt.Errorf("%w: provider name", core.ErrConflict)
			}
		}
		if p.ID == "" {
			p.ID = uid()
		}
		return p, put(tx, "providers", p.ID, p)
	})
}

func (e *Engine) clientForProvider(ctx context.Context, p Provider, remote string, vision bool) (*core.Model, error) {
	cfg, err := e.providerConfig(ctx, p, remote, vision)
	if err != nil {
		return nil, err
	}
	cfg.HTTPClient = p.ModelHTTPClient(cfg.HTTPClient)
	return core.NewModel(cfg)
}

func (s modelsService) Discover(ctx context.Context, providerID string) ([]core.ModelInfo, error) {
	p, err := read[Provider](ctx, s.Engine, "providers", providerID)
	if err != nil {
		return nil, err
	}
	var models []core.ModelInfo
	builtin := true
	if d, ok := s.cfg.Models.(ModelDiscoverer); ok {
		models, err = d.DiscoverModels(ctx, p)
		if err != nil && !errors.Is(err, core.ErrUnsupported) {
			return nil, err
		}
		builtin = err != nil
	}
	if builtin {
		if p.storesCatalog() {
			return s.discoverGateway(ctx, p)
		}
		if p.Protocol == "mock" {
			models = []core.ModelInfo{{RemoteID: "demo", Capabilities: []string{"tools", "stream"}}}
		} else {
			m, err := s.clientForProvider(ctx, p, "probe", false)
			if err != nil {
				return nil, err
			}
			models, err = m.Discover(ctx)
			if err != nil {
				return nil, err
			}
		}
	}
	out := make([]core.ModelInfo, 0, len(models))
	seen := map[string]bool{}
	for _, info := range models {
		info.RemoteID = strings.TrimSpace(info.RemoteID)
		if info.RemoteID == "" || (info.ProviderID != "" && info.ProviderID != p.ID) {
			return nil, core.ErrInvalid
		}
		if seen[info.RemoteID] {
			continue
		}
		seen[info.RemoteID] = true
		info.ProviderID = p.ID
		info.Capabilities = slices.Clone(info.Capabilities)
		out = append(out, info)
	}
	return out, nil
}

func (s modelsService) Save(ctx context.Context, info core.ModelInfo, opts ...Option) (core.ModelInfo, error) {
	info.RemoteID = strings.TrimSpace(info.RemoteID)
	if info.ProviderID == "" || info.RemoteID == "" || strings.TrimSpace(info.ID) != info.ID {
		return core.ModelInfo{}, core.ErrInvalid
	}
	if info.ID == "mock/demo" || (s.cfg.Model != nil && info.ID == s.cfg.ModelID && info.ID != "") {
		return core.ModelInfo{}, core.ErrConflict
	}
	return mutate(ctx, s.Engine, "models.save", info, opts, func(tx Transaction, _ Option) (core.ModelInfo, error) {
		p, err := get[Provider](tx, "providers", info.ProviderID)
		if err != nil {
			return core.ModelInfo{}, err
		}
		all, err := rows[core.ModelInfo](tx, "models")
		if err != nil {
			return core.ModelInfo{}, err
		}
		for _, row := range all {
			same := row.ProviderID == info.ProviderID && row.RemoteID == info.RemoteID
			if same && info.ID == "" {
				info.ID = row.ID
			}
			if same != (row.ID == info.ID) {
				return core.ModelInfo{}, fmt.Errorf("%w: model identity", core.ErrConflict)
			}
		}
		if info.ID == "" {
			info.ID = uid()
		}
		record := savedModel{ModelInfo: info, Connection: digest(raw(p)), Protocol: p.route(info.RemoteID, nil)}
		if p.storesCatalog() {
			catalog, err := get[ModelCatalog](tx, "provider_catalogs", p.ID)
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				return core.ModelInfo{}, err
			}
			for _, m := range catalog.Models {
				if m.RemoteID == info.RemoteID {
					record.Protocol = m.Protocol
					record.ReasoningLevels = p.ReasoningLevels(m.RemoteID, p.CatalogRoute(m.RemoteID, m.NativeEndpoints), m.ReasoningLevels)
					record.ContextWindow = m.ContextWindow
					record.MaxOutputTokens = m.MaxOutputTokens
					break
				}
			}
		}
		return info, put(tx, "models", info.ID, record)
	})
}

func (s modelsService) Get(ctx context.Context, id string) (core.ModelInfo, error) {
	if id == "" {
		return core.ModelInfo{}, core.ErrInvalid
	}
	info, err := read[core.ModelInfo](ctx, s.Engine, "models", id)
	if errors.Is(err, core.ErrNotFound) && id == "mock/demo" {
		return core.ModelInfo{ID: id, ProviderID: "mock", RemoteID: "demo", Capabilities: []string{"tools", "stream"}}, nil
	}
	return info, err
}

// resolveModel never silently changes an explicit binding. Host providers
// decline a lookup with ErrNotFound. Other errors must reach the caller.
func (e *Engine) resolveModel(ctx context.Context, id string) (core.LanguageModel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("%w: model ID", core.ErrInvalid)
	}
	if e.cfg.Model != nil && id == e.cfg.ModelID {
		return e.cfg.Model, nil
	}
	if e.cfg.Models != nil {
		m, err := e.cfg.Models.ResolveModel(ctx, id)
		if err == nil && m != nil {
			return m, nil
		}
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, err
		}
	}
	info, err := read[savedModel](ctx, e, "models", id)
	if errors.Is(err, core.ErrNotFound) && id == "mock/demo" {
		return core.NewModel(core.ModelConfig{Protocol: "mock", RemoteID: "demo"})
	}
	if err != nil {
		return nil, err
	}
	p, err := read[Provider](ctx, e, "providers", info.ProviderID)
	if err != nil {
		return nil, err
	}
	vision := slices.Contains(info.Capabilities, "vision") || slices.Contains(info.Capabilities, "image")
	protocol := p.route(info.RemoteID, nil)
	if info.Connection == digest(raw(p)) && info.Protocol != "" {
		protocol = info.Protocol
	}
	adapter := p.Adapter()
	cfg := core.ModelConfig{ProviderID: p.ID, Protocol: p.Protocol, Endpoint: p.Endpoint, RemoteID: info.RemoteID,
		Vision: vision, CredentialRef: p.CredentialRef, HTTPClient: e.cfg.HTTPClient}
	if adapter.Descriptor().Auth == "" {
		cfg, err = e.providerConfig(ctx, p, info.RemoteID, vision)
		if err != nil {
			return nil, err
		}
		cfg.Protocol = protocol
	}
	if info.Connection == digest(raw(p)) {
		cfg.ReasoningLevels = info.ReasoningLevels
		cfg.ReasoningSummary = slices.Contains(info.Capabilities, "reasoning")
		cfg.ContextWindow = info.ContextWindow
		cfg.MaxOutputTokens = info.MaxOutputTokens
	}
	return adapter.NewModel(cfg, e.cfg.Credentials)
}

func bindingKey(scope, purpose string) string { return string(raw([]string{scope, purpose})) }

func (e *Engine) sessionModel(ctx context.Context, scope string) (string, error) {
	b, err := read[Binding](ctx, e, "model_bindings", bindingKey(scope, "chat"))
	if err == nil {
		return b.ModelID, nil
	}
	if !errors.Is(err, core.ErrNotFound) {
		return "", err
	}
	if e.cfg.ModelID == "" {
		return "", fmt.Errorf("%w: configure a chat model", core.ErrNotFound)
	}
	return e.cfg.ModelID, nil
}

// Sample the external binding before entering a store transaction.
func (e *Engine) approvalHostModel() ReviewerSelection {
	if e.cfg.SessionPolicy != nil {
		return e.cfg.SessionPolicy.Reviewer()
	}
	if e.cfg.ApprovalModelID != nil {
		return ReviewerSelection{ModelID: e.cfg.ApprovalModelID()}
	}
	return ReviewerSelection{}
}

type modelBindingRow struct {
	Binding
	ApprovalModelRevision int64
}

// Always bind the session revision, including when an override was cleared.
// A stored global binding matters only when it actually selects the reviewer.
func (e *Engine) bindReviewer(r Reader, session sessionRow, hostModel ReviewerSelection, b *ApprovalBinding) error {
	b.SessionReviewerRevision = session.ApprovalModelRevision
	b.GlobalReviewerRevision = 0
	if session.ApprovalModelID != "" || e.cfg.SessionPolicy != nil || e.cfg.ApprovalModelID != nil {
		b.ModelID = hostModel.ForSession(session.ModelID, session.ApprovalModelID)
		return nil
	}
	global, err := get[modelBindingRow](r, "model_bindings", bindingKey("", PurposeApproval))
	if errors.Is(err, core.ErrNotFound) {
		b.ModelID = ""
		return nil
	}
	b.ModelID, b.GlobalReviewerRevision = global.ModelID, global.ApprovalModelRevision
	return err
}

// Resolve exactly the selected model outside the store, without retrying
// another route if a manual selection is missing or invalid.
func (e *Engine) resolveReviewer(ctx context.Context, modelID string) (core.LanguageModel, error) {
	if strings.TrimSpace(modelID) == "" {
		return nil, fmt.Errorf("%w: approval model ID is empty", core.ErrNotFound)
	}
	return e.resolveModel(ctx, modelID)
}

func (s modelsService) Bind(ctx context.Context, b Binding, opts ...Option) (Receipt, error) {
	if strings.TrimSpace(b.Purpose) == "" || strings.TrimSpace(b.Purpose) != b.Purpose {
		return Receipt{}, core.ErrInvalid
	}
	if _, err := s.resolveModel(ctx, b.ModelID); err != nil {
		return Receipt{}, err
	}
	return mutate(ctx, s.Engine, "models.bind", b, opts, func(tx Transaction, _ Option) (Receipt, error) {
		key := bindingKey(b.Scope, b.Purpose)
		if b.Scope == "" && b.Purpose == PurposeApproval {
			current, err := get[modelBindingRow](tx, "model_bindings", key)
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				return Receipt{}, err
			}
			if current.ModelID != b.ModelID {
				current.ApprovalModelRevision++
			}
			current.Binding = b
			return receipt(b.ModelID, "Applied", 0), put(tx, "model_bindings", key, current)
		}
		return receipt(b.ModelID, "Applied", 0), put(tx, "model_bindings", key, b)
	})
}

var (
	ErrModelContinuation = fmt.Errorf("%w: incompatible signed continuation", core.ErrDenied)
	ErrModelTools        = fmt.Errorf("%w: model cannot use the active tool set", core.ErrUnsupported)
	ErrModelVision       = fmt.Errorf("%w: model cannot read images in context", core.ErrUnsupported)
	ErrModelEffort       = fmt.Errorf("%w: reasoning effort", core.ErrUnsupported)
)

func protocolOwner(model core.LanguageModel) string {
	if m, ok := model.(interface{ ProtocolIdentity() string }); ok {
		return m.ProtocolIdentity()
	}
	return ""
}

func modelSwitchFrame(r Reader, task taskRow, owner string) (executionFrame, error) {
	frame, err := get[executionFrame](r, "frames", task.ID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return frame, err
	}
	if frame.summaryPlan() != nil || task.SummaryOnly || frame.Failure != "" {
		return frame, core.ErrBusy
	}
	if frame.Protocol != nil && (owner == "" || frame.Protocol.Owner != owner) {
		return frame, ErrModelContinuation
	}
	return frame, nil
}

func applyModelSwitch(tx Transaction, r *runRow, task taskRow, req ModelSwitch, effort string, capacity ContextUsage) error {
	changed := task.ModelID != req.ModelID || task.ReasoningEffort != effort
	task.ModelID, task.ReasoningEffort = req.ModelID, effort
	task.Version++
	if err := put(tx, "tasks", task.ID, task); err != nil {
		return err
	}
	r.ModelID, r.ModelSwitchReason = req.ModelID, req.Reason
	r.Version++
	if changed {
		prev, err := readContextUsage(tx, r.ID, task.ID)
		if err != nil {
			return err
		}
		if prev != nil {
			capacity.Version = prev.Version + 1
			if err := saveContextUsage(tx, r, task.ID, capacity); err != nil {
				return err
			}
		}
	}
	return emit(tx, r, Event{TaskID: r.TaskID, Kind: "model.switched", Data: raw(req)})
}

func (s modelsService) Switch(ctx context.Context, req ModelSwitch, opts ...Option) (Receipt, error) {
	// A managed workspace must atomically switch session, run and root task.
	if s.cfg.SessionPolicy != nil {
		return Receipt{}, core.ErrDenied
	}
	if strings.TrimSpace(req.Reason) == "" || req.RunID == "" {
		return Receipt{}, core.ErrInvalid
	}
	next, err := s.resolveModel(ctx, req.ModelID)
	if err != nil {
		return Receipt{}, err
	}
	owner := protocolOwner(next)
	capacity := contextCapacity(next, req.ModelID, s.cfg.ContextWindow)
	run, err := s.Runs().Status(ctx, req.RunID)
	if err != nil {
		return Receipt{}, err
	}
	before, err := read[taskRow](ctx, s.Engine, "tasks", run.TaskID)
	if err != nil {
		return Receipt{}, err
	}
	effort := before.ReasoningEffort
	if !supportsEffort(next, effort) {
		effort = ""
	}
	return mutate(ctx, s.Engine, "models.switch", req, opts, func(tx Transaction, o Option) (Receipt, error) {
		r, err := get[runRow](tx, "runs", req.RunID)
		if err != nil {
			return Receipt{}, err
		}
		if err = requireVersion(o, r.Version); err != nil {
			return Receipt{}, err
		}
		if terminal(r.State) || r.State == "CancelRequested" || r.State == "Committing" {
			return Receipt{}, core.ErrConflict
		}
		task, err := get[taskRow](tx, "tasks", r.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		if task.ID != before.ID || task.RunID != r.ID || task.ReasoningEffort != before.ReasoningEffort || task.Cancel || terminal(task.State) || task.State == "Committing" {
			return Receipt{}, core.ErrConflict
		}
		frame, err := modelSwitchFrame(tx, task, owner)
		if err != nil {
			return Receipt{}, err
		}
		if err = markModelChange(tx, &r, task, frame, req.ModelID, effort, owner); err != nil {
			return Receipt{}, err
		}
		err = applyModelSwitch(tx, &r, task, req, effort, capacity)
		return receipt(r.ID, "Applied", r.Version), err
	})
}
