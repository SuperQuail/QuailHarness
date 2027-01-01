package workbench

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/sshtarget"
)

const (
	Unconnected  = "unconnected"
	Connecting   = "connecting"
	Ready        = "ready"
	Disconnected = "disconnected"
	Conflict     = "conflict"
	Pending      = "pending"
)

// Connection is transient. Epoch identifies one local handshake, Generation
// identifies the remote user service. Neither grants access after a restart.
type Connection struct {
	State      string
	Epoch      int64
	Generation string
	Access     core.AccessMode
	InFlight   int
	Sandbox    bool
	Stop       string
}

// Transport reports closure of one link (including missed heartbeat). The
// guard is called outside transport locks and covers cached engine handles.
type Transport interface {
	Remote
	NodeID() string
	Generation() string
	Capabilities() []string
	Done() <-chan struct{}
	BindOperations(func(bool) (func(error), error))
}

func validRemote(w Workspace) bool {
	return sshtarget.Valid(w.Host) && w.NodeID == sshtarget.Node(w.Host) && sshtarget.Root(w.Root) && sshtarget.Identifier(w.Identity) && strings.TrimSpace(w.Identity) != "" && w.Version > 0
}
func (m *Manager) validGrant(mode core.AccessMode) bool {
	return mode == core.ReadOnly || mode == core.WorkspaceWrite || mode == "" && !m.cfg.RequireTransport
}
func (m *Manager) grant(mode core.AccessMode) core.AccessMode {
	if mode == core.ReadOnly || m.cfg.Engine.Mode == core.ReadOnly {
		return core.ReadOnly
	}
	return core.WorkspaceWrite
}
func (m *Manager) changed(w Workspace) {
	if f := m.cfg.ConnectionChanged; f != nil {
		f(w)
	}
}
func (m *Manager) Connection(id string) Connection {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.slots[id]
	if s == nil || s.connection.State == "" {
		return Connection{State: Unconnected, Stop: "none"}
	}
	c := s.connection
	if c.State == Ready || c.State == Pending {
		select {
		case <-s.done:
			c.State = Disconnected
		default:
		}
	}
	return c
}
func (s *slot) unwatch() {
	if s.watch != nil {
		close(s.watch)
		s.watch = nil
	}
	s.done = nil
}

// Checked both on new registration and every subsequent acquisition.
func (m *Manager) validateTransport(w Workspace, repo string, r Remote) error {
	if r == nil || !validRemote(w) || r.Identity() != w.Identity || r.Root() != w.Root || r.RepositoryID() != repo {
		return core.ErrConflict
	}
	tr, ok := r.(Transport)
	if !ok {
		if m.cfg.RequireTransport {
			return core.ErrUnsupported
		}
		return nil
	}
	if tr.NodeID() != w.NodeID || !sshtarget.Identifier(tr.Generation()) || strings.TrimSpace(tr.Generation()) == "" {
		return core.ErrConflict
	}
	if tr.Done() == nil || !slices.Contains(tr.Capabilities(), "reconcile") {
		return core.ErrUnsupported
	}
	select {
	case <-tr.Done():
		return core.ErrOutcomeUnknown
	default:
		return nil
	}
}

// Manager.mu is held. Only immutable metadata is consulted here.
func (m *Manager) bindLocked(w Workspace, repo string, s *slot, r Remote, mode core.AccessMode) {
	s.unwatch()
	s.bound = w
	if s.connection.Epoch == 0 {
		s.connection.Epoch = 1
	}
	epoch := s.connection.Epoch
	s.connection = Connection{State: Ready, Epoch: epoch, Access: m.grant(mode), Stop: "none"}
	tr, ok := r.(Transport)
	if !ok {
		return
	}
	if m.cfg.RequireTransport {
		s.connection.State = Pending
	}
	s.connection.Generation = tr.Generation()
	s.connection.Sandbox = slices.Contains(tr.Capabilities(), "sandbox")
	watch, done := make(chan struct{}), tr.Done()
	s.watch, s.done = watch, done
	tr.BindOperations(func(write bool) (func(error), error) { return m.admit(w, repo, s, tr, epoch, write) })
	go func() {
		select {
		case <-watch:
			return
		case <-done:
		}
		m.mu.Lock()
		if s.watch != watch || s.connection.Epoch != epoch {
			m.mu.Unlock()
			return
		}
		if s.connection.InFlight > 0 || s.connection.State == Pending || s.connection.Stop == "requested" {
			s.connection.Stop = "unknown"
		}
		s.connection.State = Disconnected
		m.mu.Unlock()
		m.changed(w)
	}()
}

// Never perform network or storage IO while holding the catalog lock.
func (m *Manager) admit(w Workspace, repo string, s *slot, tr Transport, epoch int64, write bool) (func(error), error) {
	m.mu.Lock()
	c := &s.connection
	if c.Epoch != epoch || s.bound != w || s.done != tr.Done() || c.Generation != tr.Generation() || tr.Root() != w.Root || tr.Identity() != w.Identity || tr.NodeID() != w.NodeID || tr.RepositoryID() != repo || !slices.Contains(m.data.Workspaces, w) || w.RepositoryID != "" && !slices.ContainsFunc(m.data.Repositories, func(r Repository) bool {
		return r.ID == w.RepositoryID && r.NodeID == w.NodeID && r.ProjectID == w.ProjectID && r.Identity == repo
	}) {
		m.mu.Unlock()
		return nil, core.ErrConflict
	}
	select {
	case <-s.done:
		m.mu.Unlock()
		return nil, core.ErrOutcomeUnknown
	default:
	}
	if c.State != Ready && c.State != Pending || write && (m.closed || c.Stop == "requested" || c.Access != core.WorkspaceWrite) {
		m.mu.Unlock()
		return nil, core.ErrDenied
	}
	if write && c.State == Pending {
		m.mu.Unlock()
		return nil, core.ErrOutcomeUnknown
	}
	c.InFlight++
	m.mu.Unlock()
	if write {
		m.changed(w)
	}
	return func(err error) {
		m.mu.Lock()
		if s.connection.Epoch != epoch {
			m.mu.Unlock()
			return
		}
		c.InFlight--
		if write && errors.Is(err, core.ErrOutcomeUnknown) && c.State == Ready {
			c.State = Pending
		}
		m.mu.Unlock()
		if write {
			m.changed(w)
		}
	}, nil
}

// SetPending fences late reconciliation replies from previous transports.
func (m *Manager) SetPending(id string, epoch int64, pending bool) bool {
	m.mu.Lock()
	s := m.slots[id]
	if s == nil || epoch != s.connection.Epoch || s.connection.State != Ready && s.connection.State != Pending {
		m.mu.Unlock()
		return false
	}
	state := Ready
	if pending {
		state = Pending
	}
	changed := s.connection.State != state
	s.connection.State = state
	w := s.bound
	m.mu.Unlock()
	if changed {
		m.changed(w)
	}
	return true
}

// Connect starts a new explicit directory grant. Passive Runner and Engine
// acquisition never invoke the dialer, even when a catalog was restored.
func (m *Manager) Connect(ctx context.Context, id string, mode core.AccessMode) error {
	if !m.validGrant(mode) {
		return core.ErrDenied
	}
	if err := m.begin(ctx); err != nil {
		return err
	}
	defer m.active.Done()
	_, _, err := m.acquireWithAccess(ctx, id, m.cfg.RequireTransport, true, nil, mode)
	return err
}

func (m *Manager) remoteSlot(ctx context.Context, w Workspace, repo string, s *slot, reconnect bool, mode core.AccessMode) error {
	if !reconnect {
		c := m.Connection(w.ID)
		if c.State == Conflict {
			return core.ErrConflict
		}
		if s.runner == nil || c.State != Ready && c.State != Pending {
			return core.ErrDenied
		}
		r := s.runner.(Remote)
		if err := m.validateTransport(w, repo, r); err != nil || s.bound != w || generation(r) != c.Generation {
			if err == nil {
				err = core.ErrConflict
			}
			return m.failRemote(w, s, err)
		}
		return nil
	}
	if m.cfg.Remote == nil {
		return core.ErrUnsupported
	}
	// A new directory grant gets a separate client. Old Engine handles must
	// never acquire the new lease, including after a service restart.
	if m.cfg.RequireTransport && s.runner != nil {
		if err := m.disconnect(ctx, w, s); err != nil && !errors.Is(err, core.ErrOutcomeUnknown) {
			return err
		}
	}
	m.mu.Lock()
	s.unwatch()
	s.connection = Connection{State: Connecting, Epoch: s.connection.Epoch + 1, Access: m.grant(mode), Stop: "none"}
	m.mu.Unlock()
	m.changed(w)
	if s.engine != nil {
		err := s.engine.Close()
		s.engine = nil
		if err != nil {
			return m.failRemote(w, s, err)
		}
	}
	var r Remote
	var err error
	if s.runner != nil {
		r = s.runner.(Remote)
		err = r.Reconnect(ctx)
	} else {
		r, err = m.cfg.Remote(ctx, w)
		if r != nil {
			s.runner = r
		}
	}
	if err == nil {
		err = m.validateTransport(w, repo, r)
	}
	if err != nil {
		return m.failRemote(w, s, err)
	}
	m.mu.Lock()
	// A revocation cancels dials before taking this same lock to fence
	// writes. A late transport must never bind after that boundary.
	if err = ctx.Err(); err != nil {
		m.mu.Unlock()
		return m.failRemote(w, s, err)
	}
	m.bindLocked(w, repo, s, r, mode)
	m.mu.Unlock()
	m.changed(w)
	return nil
}
func generation(r Remote) string {
	if tr, ok := r.(Transport); ok {
		return tr.Generation()
	}
	return ""
}
func (m *Manager) failRemote(w Workspace, s *slot, err error) error {
	m.mu.Lock()
	s.unwatch()
	s.connection.State = Disconnected
	if errors.Is(err, core.ErrConflict) {
		s.connection.State = Conflict
	}
	m.mu.Unlock()
	m.changed(w)
	return errors.Join(err, s.close())
}

// RequestRemoteStops revokes all current directory grants at one admission
// boundary. The host cancels in-progress connects before this call. It then
// calls Disconnect independently for each workspace to collect exit receipts.
// Do not acquire a slot lock or invoke host callbacks while fencing writes.
func (m *Manager) RequestRemoteStops() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.slots {
		if s.bound.Host != "" && (s.connection.State == Ready || s.connection.State == Pending) {
			s.connection.Stop = "requested"
		}
	}
}

func (m *Manager) Disconnect(ctx context.Context, id string) error {
	if err := m.begin(ctx); err != nil {
		return err
	}
	defer m.active.Done()
	w, err := m.Workspace(ctx, id)
	if err != nil {
		return err
	}
	if w.Host == "" {
		return core.ErrDenied
	}
	m.mu.Lock()
	s := m.slots[id]
	m.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	return m.disconnect(ctx, w, s)
}

// Never hold the catalog lock during a database or network operation. The
// caller owns the slot, or has already drained all acquisitions on shutdown.
func (m *Manager) disconnect(ctx context.Context, w Workspace, s *slot) error {
	if s.runner == nil && s.engine == nil {
		return nil
	}
	var stopErr error
	if s.engine != nil && m.cfg.RequireTransport {
		m.mu.Lock()
		s.connection.Stop = "requested"
		m.mu.Unlock()
		m.changed(w)
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		stopErr = s.engine.StopRemote(stop)
		pending, err := s.engine.RemotePending(stop)
		if pending || err != nil || stop.Err() != nil || stopErr != nil {
			stopErr = errors.Join(core.ErrOutcomeUnknown, stopErr, err, stop.Err())
		}
		cancel()
	}
	m.mu.Lock()
	if s.connection.Stop == "requested" || stopErr != nil {
		if stopErr != nil || s.connection.InFlight != 0 || s.connection.State == Disconnected {
			s.connection.Stop = "unknown"
			stopErr = errors.Join(core.ErrOutcomeUnknown, stopErr)
		} else {
			s.connection.Stop = "confirmed"
		}
	}
	s.unwatch()
	s.connection.State = Disconnected
	m.mu.Unlock()
	m.changed(w)
	return errors.Join(stopErr, s.close())
}

// The active index is authoritative. A failed query, including a failed
// refresh of that index, never grants write access.
func (m *Manager) reconcile(ctx context.Context, w Workspace, s *slot) error {
	c := m.Connection(w.ID)
	if c.State != Pending && c.State != Ready || s.engine == nil {
		return core.ErrDenied
	}
	if !m.SetPending(w.ID, c.Epoch, true) {
		return core.ErrConflict
	}
	err := s.engine.ReconcileRemote(ctx)
	pending, readErr := s.engine.RemotePending(ctx)
	if readErr != nil {
		return errors.Join(core.ErrOutcomeUnknown, readErr)
	}
	if err != nil && !errors.Is(err, core.ErrOutcomeUnknown) {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !m.SetPending(w.ID, c.Epoch, pending || err != nil) {
		return core.ErrConflict
	}
	return nil
}

// Reconcile checks original receipts without redialing or renewing a grant.
func (m *Manager) Reconcile(ctx context.Context, id string, epoch int64) error {
	if err := m.begin(ctx); err != nil {
		return err
	}
	defer m.active.Done()
	w, err := m.Workspace(ctx, id)
	if err != nil {
		return err
	}
	if w.Host == "" {
		return core.ErrDenied
	}
	m.mu.Lock()
	s := m.slots[id]
	m.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	c := m.Connection(id)
	if c.Epoch != epoch || c.InFlight != 0 || s.bound != w {
		return core.ErrConflict
	}
	return m.reconcile(ctx, w, s)
}

func (m *Manager) remoteConfig(cfg *app.Config, w Workspace) {
	c := m.Connection(w.ID)
	if c.Access == core.ReadOnly {
		cfg.Mode = core.ReadOnly
	}
	if m.cfg.RemotePolicy != nil {
		p := m.cfg.RemotePolicy(w, c.Epoch)
		p.Workspace = w
		p.Ceiling = app.LimitAccess(cfg.Mode, c.Access)
		if p.AuthorizeModel == nil {
			p.AuthorizeModel = func(string) error { return core.ErrDenied }
		}
		bound := p.EngineConfig()
		cfg.Model = nil
		cfg.ModelID, cfg.Models, cfg.SessionPolicy, cfg.ApprovalModelID = bound.ModelID, p, p, bound.ApprovalModelID
		cfg.Mode, cfg.Toolset = bound.Mode, bound.Toolset
	}
}
