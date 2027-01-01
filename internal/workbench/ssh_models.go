package workbench

import (
	"errors"
	"net/url"
	"strconv"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

var errSSHOutbound = errors.Join(core.ErrDenied, errors.New("SSH model destination is not authorized"))

type sshGrant struct {
	workspace catalog.Workspace
	epoch     int64
	source    *settings.Store
	version   int64
	revision  int64 // per workspace and connection, including empty replacements
	routes    map[string]bool
}

// Route IDs are the exact immutable session pins, including the provider,
// endpoint, protocol, preset, requested model, route and tool capabilities.
func (h *host) sshDestinations(s catalog.SessionSettings) ([]string, map[string]string) {
	m := h.policy().Catalog(s)
	labels := map[string]string{}
	order := []string{}
	if h.fallbackID != "" && h.fallback != nil {
		order = append(order, h.fallbackID)
		labels[h.fallbackID] = "环境模型 · " + h.label
		if h.demo {
			labels[h.fallbackID] = demoLabel
		}
	}
	if !h.demo {
		for _, route := range s.Models {
			pin := m.Pins[route.ID]
			if pin == "" {
				continue
			}
			label := route.Provider + " · " + m.Label(pin)
			if route.Request != "" && route.Request != m.Label(pin) {
				label += " (" + route.Request + ")"
			}
			if u, err := url.Parse(route.Endpoint); err == nil && u.Host != "" {
				label += " · " + u.Host
			}
			order = append(order, pin)
			labels[pin] = label
		}
	}
	return order, labels
}
func (h *host) sshAccess(w catalog.Workspace, c catalog.Connection, q request) (object, error) {
	source := h.store()
	if source == nil {
		return nil, errSettings
	}
	snap := source.Snapshot()
	order, labels := h.sshDestinations(catalogSettings(snap.Document.Catalog))
	g, err := h.sshGrantSnapshot(w, c.Epoch, source, snap.Version, labels, q)
	if err != nil {
		return nil, err
	}
	if q.Op == "sshAuthorize" {
		h.publish(stateChange{kind: "workspace.updated", workspaceID: w.ID, projectID: w.ProjectID})
	}
	valid := g.workspace == w && g.epoch == c.Epoch && g.source == source && g.version == snap.Version
	routes := make([]object, 0, len(order))
	for _, id := range order {
		routes = append(routes, object{"id": id, "label": labels[id], "allowed": valid && g.routes[id]})
	}
	return object{"routes": routes, "sshEpoch": c.Epoch, "configVersion": snap.Version, "grantRevision": g.revision}, nil
}

// Read or replace the entire grant under the same source and configuration
// lock. Route maps are immutable once published, including empty revocations.
func (h *host) sshGrantSnapshot(w catalog.Workspace, epoch int64, source *settings.Store, version int64, labels map[string]string, q request) (sshGrant, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.settings != source {
		return sshGrant{}, core.ErrConflict
	}
	unlock, err := source.LockVersion(version)
	if err != nil {
		return sshGrant{}, err
	}
	defer unlock()
	h.sshMu.Lock()
	defer h.sshMu.Unlock()
	c := h.manager.Connection(w.ID)
	if c.Epoch != epoch {
		return sshGrant{}, core.ErrConflict
	}
	if !h.ssh || h.sshDisabled || c.Stop == "requested" || c.State != catalog.Ready && c.State != catalog.Pending {
		return sshGrant{}, core.ErrDenied
	}
	g := h.sshGrants[w.ID]
	if g.epoch != epoch {
		g = sshGrant{}
	}
	if q.Op != "sshAuthorize" {
		return g, nil
	}
	if q.Version != epoch || q.ConfigVersion == nil || *q.ConfigVersion != version || q.GrantRevision == nil || *q.GrantRevision != g.revision {
		return sshGrant{}, core.ErrConflict
	}
	if q.Decision != "confirm" || q.RouteIDs == nil || len(q.RouteIDs) > len(labels) {
		return sshGrant{}, core.ErrDenied
	}
	routes := make(map[string]bool, len(q.RouteIDs))
	for _, pin := range q.RouteIDs {
		if pin == "" || labels[pin] == "" || routes[pin] {
			return sshGrant{}, core.ErrDenied
		}
		routes[pin] = true
	}
	if h.sshGrants == nil {
		h.sshGrants = make(map[string]sshGrant)
	}
	g = sshGrant{workspace: w, epoch: epoch, source: source, version: version, revision: g.revision + 1, routes: routes}
	h.sshGrants[w.ID] = g
	h.sshRevision.Add(1)
	return g, nil
}

func (h *host) authorizeSSHRoute(w catalog.Workspace, epoch int64, pin string) error {
	if pin == "" || w.Host == "" || epoch <= 0 || h.manager == nil || h.life != nil && h.life.Err() != nil {
		return errSSHOutbound
	}
	source := h.store()
	if source == nil {
		return errSSHOutbound
	}
	version := source.Snapshot().Version
	h.sshMu.RLock()
	defer h.sshMu.RUnlock()
	c := h.manager.Connection(w.ID)
	if !h.ssh || h.sshDisabled || c.Epoch != epoch || c.State != catalog.Ready || c.Stop == "requested" {
		return errSSHOutbound
	}
	if h.demo && pin == h.fallbackID {
		return nil
	}
	g := h.sshGrants[w.ID]
	if g.workspace != w || g.epoch != epoch || g.source != source || g.version != version || !g.routes[pin] {
		return errSSHOutbound
	}
	return nil
}

func (h *host) sshPolicy(w catalog.Workspace, epoch int64) catalog.SessionPolicy {
	check := func(pin string) error { return h.authorizeSSHRoute(w, epoch, pin) }
	p := h.checkedPolicy(check)
	p.Workspace = w
	p.Ceiling = core.ReadOnly
	if h.sshWritable(w.ID) && h.manager.Connection(w.ID).Epoch == epoch {
		p.Ceiling = core.WorkspaceWrite
	}
	return p
}
func (h *host) checkedPolicy(check func(string) error) catalog.SessionPolicy {
	p := h.policy()
	p.AuthorizeModel = check
	p.Snapshot = func() catalog.SessionSettings { return h.checkedSnapshot(check) }
	// Recreate the same concrete adapter with a guarded HTTP transport. An
	// externally supplied fallback lacking a checked factory cannot be used.
	if !p.Demo && h.fallback != nil {
		pin := h.fallbackID
		var model core.LanguageModel
		if h.bindFallback != nil {
			model = h.bindFallback(func() error { return check(pin) })
		}
		p.Fallback = func() (string, string, core.LanguageModel) { return pin, h.label, model }
	}
	return p
}

// Bot history belongs to the same set of remote disclosures as the request.
func (h *host) botHistoryKey(pin string) string {
	return pin + "\x00" + strconv.FormatInt(h.sshRevision.Load(), 10)
}
