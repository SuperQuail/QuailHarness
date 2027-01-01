package workbench

import (
	"context"
	"crypto/rand"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/sshtarget"
)

func (m *Manager) OpenWorkspace(ctx context.Context, in OpenInput) (Workspace, error) {
	if err := m.begin(ctx); err != nil {
		return Workspace{}, err
	}
	defer m.active.Done()
	if strings.TrimSpace(in.Root) == "" || !utf8.ValidString(in.Name) || unsafeRoot(in.Root) {
		return Workspace{}, core.ErrInvalid
	}
	w := Workspace{ID: rand.Text(), ProjectID: in.ProjectID, Name: strings.TrimSpace(in.Name), Host: in.Host, Root: in.Root, Version: 1, NodeID: "local"}
	c, err := m.snapshot(ctx)
	if err != nil {
		return Workspace{}, err
	}
	if in.ProjectID != "" && !slices.ContainsFunc(c.Projects, func(p Project) bool { return p.ID == in.ProjectID }) {
		return Workspace{}, core.ErrNotFound
	}
	var repo Repository
	var conn Remote
	if w.Host == "" {
		w.Root, w.Identity, err = localRoot(w.Root, m.cfg.DataDir)
		if err != nil {
			return Workspace{}, err
		}
		repo, err = repository(ctx, w.Root, m.cfg.DataDir)
		if err != nil {
			return Workspace{}, err
		}
		if w.Name == "" {
			w.Name = filepath.Base(w.Root)
		}
	} else {
		if !sshtarget.Valid(w.Host) || !sshtarget.Root(w.Root) || !m.validGrant(in.Access) {
			return Workspace{}, core.ErrInvalid
		}
		if m.cfg.Remote == nil {
			return Workspace{}, core.ErrUnsupported
		}
		w.NodeID = sshtarget.Node(w.Host)
		for _, old := range c.Workspaces {
			if old.NodeID == w.NodeID && old.Root == w.Root {
				if w.ProjectID != "" && w.ProjectID != old.ProjectID {
					return Workspace{}, core.ErrDenied
				}
				if err = m.Connect(ctx, old.ID, in.Access); err != nil {
					return Workspace{}, err
				}
				return old, nil
			}
		}
		conn, err = m.cfg.Remote(ctx, w)
		if err != nil {
			return Workspace{}, err
		}
		if conn == nil {
			return Workspace{}, core.ErrInvalid
		}
		defer func() {
			if conn != nil {
				conn.Close()
			}
		}()
		w.Root, w.Identity = conn.Root(), conn.Identity()
		if !validRemote(w) || m.cfg.RequireTransport && w.Root != in.Root {
			return Workspace{}, core.ErrDenied
		}
		repo = Repository{Root: w.Root, Identity: conn.RepositoryID()}
		if err = m.validateTransport(w, repo.Identity, conn); err != nil {
			return Workspace{}, err
		}
		if !sshtarget.Identifier(repo.Identity) {
			return Workspace{}, core.ErrInvalid
		}
		if w.Name == "" {
			w.Name = path.Base(w.Root)
		}
	}
	m.mu.Lock()
	err = m.registerLocked(ctx, &w, repo, &conn, in.Access)
	registered := m.slots[w.ID]
	m.mu.Unlock()
	if err != nil {
		return Workspace{}, err
	}
	if w.Host != "" {
		m.changed(w)
		if m.cfg.RequireTransport {
			if _, err = m.Engine(ctx, w.ID); err != nil {
				// Cancellation can arrive after registration, before Engine
				// acquires the slot. Never leave that initial grant live or
				// close a newer connection that already took its place.
				registered.mu.Lock()
				if registered.runner != nil && m.Connection(w.ID).Epoch == 1 {
					err = m.failRemote(w, registered, err)
				}
				registered.mu.Unlock()
				return Workspace{}, err
			}
		}
	}
	return w, nil
}

func (m *Manager) registerLocked(ctx context.Context, target *Workspace, repo Repository, remote *Remote, access core.AccessMode) error {
	w := *target
	if m.closed {
		return core.ErrDenied
	}
	var err error
	if err = ctx.Err(); err != nil {
		return err
	}
	next := m.data
	for _, r := range next.Repositories {
		if r.NodeID == w.NodeID && r.Identity == repo.Identity {
			if w.Host == "" && !samePath(r.Root, repo.Root) {
				return core.ErrConflict
			}
			if w.ProjectID != "" && w.ProjectID != r.ProjectID {
				return core.ErrDenied
			}
			w.RepositoryID = r.ID
			w.ProjectID = r.ProjectID
		}
	}
	for _, old := range next.Workspaces {
		if old.NodeID != w.NodeID {
			if old.Host != "" && w.Host != "" && old.Identity == w.Identity {
				return core.ErrConflict
			}
			continue
		}
		same, intersect := old.Root == w.Root, strings.HasPrefix(old.Root, w.Root+"/") || strings.HasPrefix(w.Root, old.Root+"/")
		if w.Host == "" {
			same = samePath(old.Root, w.Root)
			if !same && old.Identity == w.Identity {
				// 仅原路径仍指向该物理目录时，才可按别名复用。
				id, err := directoryID(old.Root)
				same = err == nil && id == old.Identity
			}
			intersect = overlap(old.Root, w.Root)
		}
		if same || old.Identity == w.Identity {
			if !same || old.Identity != w.Identity || old.RepositoryID != w.RepositoryID || repo.Identity != "" && w.RepositoryID == "" {
				return core.ErrConflict
			}
			if w.ProjectID != "" && w.ProjectID != old.ProjectID {
				return core.ErrDenied
			}
			if w.Host != "" {
				return core.ErrConflict
			}
			*target = old
			return nil
		}
		if intersect {
			return core.ErrDenied
		}
	}
	if w.ProjectID == "" {
		w.ProjectID = rand.Text()
		next.Projects = append(next.Projects, Project{ID: w.ProjectID, Name: w.Name, DefaultWorkspaceID: w.ID, Version: 1})
	}
	if repo.Identity != "" && w.RepositoryID == "" {
		repo.ID, repo.NodeID, repo.ProjectID = rand.Text(), w.NodeID, w.ProjectID
		next.Repositories = append(next.Repositories, repo)
		w.RepositoryID = repo.ID
	}
	if !slices.ContainsFunc(next.Nodes, func(n Node) bool { return n.ID == w.NodeID }) {
		next.Nodes = append(next.Nodes, Node{ID: w.NodeID, Host: w.Host})
	}
	next.Workspaces = append(next.Workspaces, w)
	err = m.commit(next)
	if len(m.data.Workspaces) == len(next.Workspaces) {
		s := &slot{}
		if *remote != nil {
			s.runner = *remote
			m.bindLocked(w, repo.Identity, s, *remote, access)
			*remote = nil
		}
		m.slots[w.ID] = s
	}
	if err != nil {
		return err
	}
	*target = w
	return nil
}
