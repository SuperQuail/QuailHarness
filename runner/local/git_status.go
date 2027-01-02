package local

import (
	"context"
	"os"
	"sync"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/startuptrace"
	"github.com/superquail/quailharness/runner/local/internal/gitstate"
)

// The pinned handle distinguishes two checkouts at the same pathname. The
// registry that owns it is never shared across independently opened runners.
type gitKey struct {
	root *os.Root
	ref  core.WorkspaceRef
}

type gitBinding struct {
	key    gitKey
	view   *Runner
	marker os.FileInfo
}

func (r *Runner) bindGit(ctx context.Context, ref core.WorkspaceRef) (gitBinding, error) {
	view := r
	var err error
	if ref == (core.WorkspaceRef{}) {
		_, err = r.directory(".")
	} else {
		view, err = r.checkout(ctx, ref)
	}
	if err != nil {
		return gitBinding{}, err
	}
	marker, err := view.root.Lstat(".git")
	if err != nil || !marker.IsDir() && !marker.Mode().IsRegular() {
		return gitBinding{}, core.ErrInvalid
	}
	return gitBinding{gitKey{view.root, ref}, view, marker}, nil
}

func sameMarker(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && (a.IsDir() || a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()))
}

func (b gitBinding) verify(root string) error {
	if root != b.view.cfg.Root {
		return core.ErrConflict
	}
	if _, err := b.view.directory("."); err != nil {
		return err
	}
	marker, err := b.key.root.Lstat(".git")
	if err != nil || !sameMarker(b.marker, marker) {
		return core.ErrConflict
	}
	return nil
}

type statusReader func(context.Context, string) (gitstate.Status, error)

type statusCall struct {
	marker  os.FileInfo
	waiters int
	cancel  context.CancelFunc
	done    chan struct{}
	value   gitstate.Status
	err     error
}

type statusReads struct {
	mu      sync.Mutex
	active  map[gitKey]*statusCall
	writers int
	epoch   uint64
}

// A write can affect more than its target (for example the shared Git refs).
// Detach old reads at admission and never share while any write is active.
// A query spanning a boundary cannot publish a pre-write result afterward.
func (s *statusReads) writing() func() {
	s.mu.Lock()
	s.active = nil
	s.writers++
	s.epoch++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.writers--
		s.epoch++
		s.mu.Unlock()
	}
}

func (s *statusReads) forget(key gitKey, call *statusCall) {
	if s.active[key] == call {
		delete(s.active, key)
	}
}

func (r *Runner) readStatus(ctx context.Context, b gitBinding, read statusReader) (gitstate.Status, error) {
	s := &r.statusReads
	s.mu.Lock()
	call := s.active[b.key]
	if call == nil || !sameMarker(call.marker, b.marker) {
		// The command belongs to all subscribers. A deadline on the first
		// request must not abort a later subscriber's work.
		work, cancel := context.WithCancel(context.Background())
		call = &statusCall{marker: b.marker, cancel: cancel, done: make(chan struct{})}
		if s.writers == 0 {
			if s.active == nil {
				s.active = make(map[gitKey]*statusCall)
			}
			s.active[b.key] = call
		}
		epoch := s.epoch
		r.workers.Go(func() {
			defer cancel()
			// Remain inside the management barrier even while a cancelled
			// command is being reaped after the last subscriber left.
			r.worktreeOps.RLock()
			defer r.worktreeOps.RUnlock()
			defer startuptrace.Start("git_status")()
			call.value, call.err = read(work, b.view.cfg.Root)
			s.mu.Lock()
			if epoch != s.epoch && call.err == nil {
				call.err = core.ErrConflict
			}
			s.forget(b.key, call)
			close(call.done)
			s.mu.Unlock()
		})
	} else {
		startuptrace.Add("git_status_join", 1)
	}
	call.waiters++
	s.mu.Unlock()

	select {
	case <-call.done:
		if err := ctx.Err(); err != nil {
			return gitstate.Status{}, err
		}
		return call.value, call.err
	case <-ctx.Done():
	case <-r.lifetime.Done():
	}
	s.mu.Lock()
	call.waiters--
	if call.waiters == 0 {
		s.forget(b.key, call)
		call.cancel()
	}
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return gitstate.Status{}, err
	}
	return gitstate.Status{}, os.ErrClosed
}
