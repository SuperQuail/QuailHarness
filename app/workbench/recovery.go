package workbench

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/internal/store"
)

type recoveryScan struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

type recoveryProbe struct {
	id   string
	file os.FileInfo
	err  error
}

// RecoverLocal 在调用方的后台协程中扫描已登记的本地工作区。两个只读探测者
// 共享一个串行恢复队列。仅在尝试恢复或某个工作区出错时同步调用 notify，
// 回调不持有目录锁或 slot 锁。未提供回调时由返回值汇总错误。
func (m *Manager) RecoverLocal(ctx context.Context, notify func(id string, err error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return os.ErrClosed
	}
	if prior := m.recovery; prior != nil {
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-prior.done:
			return prior.err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	scan := &recoveryScan{cancel: cancel, done: make(chan struct{})}
	m.recovery = scan
	m.active.Add(1)
	work := make(chan string, len(m.data.Workspaces))
	for _, w := range m.data.Workspaces {
		if w.Host == "" && w.NodeID == "local" {
			work <- w.ID
		}
	}
	close(work)
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		m.recovery = nil
		close(scan.done)
		m.mu.Unlock()
		m.active.Done()
	}()

	results := make(chan recoveryProbe, 2)
	var workers sync.WaitGroup
	for range 2 {
		workers.Go(func() {
			for id := range work {
				if err := m.lockRecovery(ctx, nil); err != nil {
					return
				}
				file, err := m.probeRecovery(ctx, id)
				if err == nil && file == nil {
					continue
				}
				select {
				case results <- recoveryProbe{id, file, err}:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		workers.Wait()
		close(results)
	}()
	for result := range results {
		if ctx.Err() != nil {
			continue // Drain and join workers before releasing the manager.
		}
		err := result.err
		if err == nil {
			_, _, err = m.acquireSlot(ctx, result.id, true, false, result.file)
		}
		if ctx.Err() == nil {
			if notify != nil {
				notify(result.id, err)
			} else if err != nil {
				scan.err = errors.Join(scan.err, err)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		scan.err = err
	}
	return scan.err
}

// Wait for foreground acquisitions before the next unit of background work.
// TryLock never waits while holding m.mu. A nil slot only gates a probe.
func (m *Manager) lockRecovery(ctx context.Context, s *slot) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		m.mu.Lock()
		if m.foreground == 0 {
			locked := s == nil || s.mu.TryLock()
			m.mu.Unlock()
			if locked {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
			continue
		}
		if m.idle == nil {
			m.idle = make(chan struct{})
		}
		idle := m.idle
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle:
		}
	}
}

func (m *Manager) probeRecovery(ctx context.Context, id string) (os.FileInfo, error) {
	m.mu.Lock()
	s := m.slots[id]
	m.mu.Unlock()
	if s.mu.TryRLock() {
		opened := s.engine != nil
		s.mu.RUnlock()
		if opened { // app.Open already ran the authoritative recovery once.
			return nil, nil
		}
	}
	dir, err := m.indexDir(id)
	if err != nil {
		return nil, err
	}
	return app.LocalRecoveryCandidate(ctx, dir)
}

func (m *Manager) verifyRecoveryIndex(id string, file os.FileInfo) error {
	dir, err := m.indexDir(id)
	if err != nil {
		return err
	}
	return store.VerifyIndex(dir, file)
}
