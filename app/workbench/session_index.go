package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/core"
)

// SessionSummary 只供显示。即使 Verified 为真，执行前也须调用 Manager.Engine。
type SessionSummary = app.SessionSummary

var (
	ErrIndexCorrupt     = store.ErrIndexCorrupt
	ErrIndexUnavailable = store.ErrIndexUnavailable
)

func validWorkspaceID(id string) bool {
	return filepath.IsLocal(id) && filepath.Base(id) == id && hostAlias.MatchString(id) && !strings.HasSuffix(id, ".")
}

// indexDir verifies only the private catalog and its descendants. A display
// request must never touch a checkout, run Git or connect to a remote host.
func (m *Manager) indexDir(id string) (string, error) {
	if !validWorkspaceID(id) {
		return "", core.ErrInvalid
	}
	if err := m.checkState(); err != nil {
		return "", err
	}
	root := filepath.Join(m.cfg.DataDir, "workspaces")
	workspace := filepath.Join(root, id)
	engine := filepath.Join(workspace, "engine")
	for _, path := range []string{m.cfg.DataDir, root, workspace, engine} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) && path != m.cfg.DataDir {
			break
		}
		if err != nil {
			return "", errors.Join(ErrIndexUnavailable, err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.Join(ErrIndexUnavailable, core.ErrDenied)
		}
	}
	return engine, nil
}

// SessionPage 按不可变的会话 ID 跨作用域分页。Next 只能原样传给 After。
func (m *Manager) SessionPage(ctx context.Context, id string, page app.Page) (app.PageOf[SessionSummary], error) {
	return m.readIndex(ctx, id, "", page)
}

// SessionSummary 按会话 ID 查找摘要，无需遍历工作区的全部会话。
func (m *Manager) SessionSummary(ctx context.Context, id, sessionID string) (SessionSummary, error) {
	if sessionID == "" {
		return SessionSummary{}, core.ErrInvalid
	}
	page, err := m.readIndex(ctx, id, sessionID, app.Page{Limit: 1})
	if err != nil {
		return SessionSummary{}, err
	}
	return page.Items[0], nil
}

func (m *Manager) readIndex(ctx context.Context, id, sessionID string, page app.Page) (app.PageOf[SessionSummary], error) {
	var empty app.PageOf[SessionSummary]
	if err := m.begin(ctx); err != nil {
		return empty, err
	}
	defer m.active.Done()
	if !validWorkspaceID(id) {
		return empty, core.ErrInvalid
	}
	m.mu.Lock()
	s := m.slots[id]
	m.mu.Unlock()
	if s == nil {
		return empty, core.ErrNotFound
	}
	dir, err := m.indexDir(id)
	if err != nil {
		return empty, err
	}
	// Keep the slot pinned during a warm read. If it is opening, validating
	// a checkout or reconnecting, the independent cold snapshot can proceed.
	if s.mu.TryRLock() {
		if s.engine != nil {
			defer s.mu.RUnlock()
			if _, err := store.CheckIndexFiles(dir); err != nil {
				return empty, errors.Join(ErrIndexUnavailable, err)
			}
			return app.ReadSessionIndex(ctx, dir, s.engine, sessionID, page)
		}
		s.mu.RUnlock()
	}
	return app.ReadSessionIndex(ctx, dir, nil, sessionID, page)
}
