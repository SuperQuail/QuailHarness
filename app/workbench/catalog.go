package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type catalog struct {
	Format       int
	Projects     []Project
	Nodes        []Node
	Repositories []Repository
	Workspaces   []Workspace
}

// Manager 独占登记目录直到引擎和连接全部关闭。网络和引擎操作不持有目录锁 mu。
type Manager struct {
	cfg       Config
	lock      *os.File
	stateID   string
	mu        sync.Mutex
	data      catalog
	slots     map[string]*slot
	closed    bool
	active    sync.WaitGroup
	scheduler local.Scheduler
	once      sync.Once
	closeErr  error

	// Foreground acquisitions take precedence over each new recovery probe
	// and engine open. All three fields are protected by mu.
	foreground int
	idle       chan struct{}
	recovery   *recoveryScan
}

func Open(ctx context.Context, cfg Config) (*Manager, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		return nil, core.ErrInvalid
	}
	dir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(dir) == dir {
		return nil, core.ErrDenied
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(dir) == dir {
		return nil, core.ErrDenied
	}
	cfg.DataDir = dir
	cfg.Engine.MCPServers = slices.Clone(cfg.Engine.MCPServers)
	f, err := os.OpenFile(filepath.Join(dir, "workbench.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockFile(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: workbench lock: %w", core.ErrConflict, err)
	}
	stateID, err := directoryID(dir)
	if err != nil {
		f.Close()
		return nil, err
	}
	m := &Manager{cfg: cfg, lock: f, stateID: stateID, slots: map[string]*slot{}}
	raw, err := os.ReadFile(m.filename())
	if errors.Is(err, os.ErrNotExist) {
		m.data.Format = 1
		return m, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &m.data)
	}
	if err == nil && m.data.Format != 1 {
		err = core.ErrInvalid
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	identities := make(map[string]bool)
	for _, w := range m.data.Workspaces {
		invalidRemote := w.Host != "" && (!validRemote(w) || identities[w.Identity])
		if w.Host != "" {
			identities[w.Identity] = true
		}
		if !validWorkspaceID(w.ID) || m.slots[w.ID] != nil || w.Identity == "" || w.Root == "" || invalidRemote || w.Host == "" && w.NodeID != "local" {
			f.Close()
			return nil, core.ErrInvalid
		}
		m.slots[w.ID] = &slot{}
	}
	return m, nil
}

func (m *Manager) filename() string { return filepath.Join(m.cfg.DataDir, "workbench.json") }

type syncError struct{ error }

func (m *Manager) checkState() error {
	id, err := directoryID(m.cfg.DataDir)
	if err != nil || id != m.stateID {
		return errors.Join(core.ErrConflict, err)
	}
	pinned, err := m.lock.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(m.lock.Name())
	if err != nil || !os.SameFile(pinned, current) {
		return errors.Join(core.ErrConflict, err)
	}
	return nil
}

// 调用者持有 mu。替换后即使同步父目录失败，内存也必须跟随可见的新版本。
func (m *Manager) commit(next catalog) error {
	if err := m.checkState(); err != nil {
		return err
	}
	f, err := os.CreateTemp(m.cfg.DataDir, ".catalog-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(next)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	err = replace(f.Name(), m.filename())
	var syncErr *syncError
	if err == nil || errors.As(err, &syncErr) {
		m.data = next
	}
	return err
}

func (m *Manager) begin(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return os.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.active.Add(1)
	return nil
}

func (m *Manager) Close() error {
	m.once.Do(func() {
		m.mu.Lock()
		m.closed = true
		if m.recovery != nil {
			m.recovery.cancel()
		}
		m.mu.Unlock()
		m.active.Wait()
		for _, w := range m.data.Workspaces {
			s := m.slots[w.ID]
			if w.Host != "" {
				m.closeErr = errors.Join(m.closeErr, m.disconnect(context.Background(), w, s))
				continue
			}
			m.closeErr = errors.Join(m.closeErr, s.close())
		}
		m.closeErr = errors.Join(m.closeErr, m.lock.Close())
	})
	return m.closeErr
}

func (m *Manager) snapshot(ctx context.Context) (catalog, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return catalog{}, os.ErrClosed
	}
	return m.data, ctx.Err()
}
func (m *Manager) ListProjects(ctx context.Context) ([]Project, error) {
	c, e := m.snapshot(ctx)
	return slices.Clone(c.Projects), e
}
func (m *Manager) ListNodes(ctx context.Context) ([]Node, error) {
	c, e := m.snapshot(ctx)
	return slices.Clone(c.Nodes), e
}
func (m *Manager) ListRepositories(ctx context.Context) ([]Repository, error) {
	c, e := m.snapshot(ctx)
	return slices.Clone(c.Repositories), e
}
func (m *Manager) ListWorkspaces(ctx context.Context) ([]Workspace, error) {
	c, e := m.snapshot(ctx)
	return slices.Clone(c.Workspaces), e
}
func (m *Manager) Workspace(ctx context.Context, id string) (Workspace, error) {
	c, err := m.snapshot(ctx)
	if err != nil {
		return Workspace{}, err
	}
	for _, w := range c.Workspaces {
		if w.ID == id {
			return w, nil
		}
	}
	return Workspace{}, core.ErrNotFound
}

func (m *Manager) RenameProject(ctx context.Context, id, name string, version int64) error {
	return m.changeProject(ctx, id, version, func(p *Project) error {
		name = strings.TrimSpace(name)
		if name == "" {
			return core.ErrInvalid
		}
		p.Name = name
		return nil
	})
}
func (m *Manager) SetDefault(ctx context.Context, id, workspaceID string, version int64) error {
	return m.changeProject(ctx, id, version, func(p *Project) error {
		for _, w := range m.data.Workspaces {
			if w.ID == workspaceID && w.ProjectID == id {
				p.DefaultWorkspaceID = w.ID
				return nil
			}
		}
		return core.ErrDenied
	})
}
func (m *Manager) changeProject(ctx context.Context, id string, version int64, change func(*Project) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return os.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	next := m.data
	next.Projects = slices.Clone(next.Projects)
	for i, p := range next.Projects {
		if p.ID == id {
			if p.Version != version {
				return core.ErrConflict
			}
			if err := change(&p); err != nil {
				return err
			}
			p.Version++
			next.Projects[i] = p
			return m.commit(next)
		}
	}
	return core.ErrNotFound
}
