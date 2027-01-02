package local

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/superquail/quailharness/core"
)

// Parallelism limits new launches. Existing jobs keep their slots until exit.
type Parallelism struct {
	Enabled                     bool
	WorkspaceLimit, GlobalLimit int
}

func (p Parallelism) limits() Parallelism {
	if p == (Parallelism{}) {
		return Parallelism{true, 4, 8}
	}
	p.WorkspaceLimit = min(32, max(1, p.WorkspaceLimit))
	p.GlobalLimit = min(64, max(1, p.GlobalLimit))
	return p
}

// Execution describes one authorized tool dispatch. It is never decoded from
// model input. Jobs retain their own execution context after promotion.
type Execution struct {
	ReviewedFiles       map[string]string // workspace-relative paths and exact read revisions
	GroupID             string
	Service             bool
	OnQueued, OnStarted func()
	BeforeStart         func() error
	queueDeadline       time.Time
}

type executionKey struct{}

func WithExecution(ctx context.Context, x Execution) context.Context {
	return context.WithValue(ctx, executionKey{}, x)
}

func executionFrom(ctx context.Context) (Execution, bool) {
	x, ok := ctx.Value(executionKey{}).(Execution)
	return x, ok
}

func (r *Runner) ParallelEnabled() bool {
	return r.parallelism().Enabled
}

func (r *Runner) BatchContext(ctx context.Context, group string) context.Context {
	return WithExecution(ctx, Execution{GroupID: group})
}

func (r *Runner) parallelism() Parallelism {
	if r.preferences != nil {
		return r.preferences().Parallelism.limits()
	}
	return Parallelism{}.limits()
}

// Scheduler is shared by all local workspaces owned by a workbench. A single
// admission decision takes both permits; waiting for a busy workspace never
// reserves a global slot. The zero value is ready to use.
type Scheduler struct {
	mu      sync.Mutex
	active  int
	waiting []*slotRequest
}

type workspaceScheduler struct {
	pool               *Scheduler
	active, foreground int
}

type slotRequest struct {
	workspace *workspaceScheduler
	limits    Parallelism
	service   bool
	ready     chan struct{}
}

func newWorkspaceScheduler(pool *Scheduler) *workspaceScheduler {
	if pool == nil {
		pool = &Scheduler{}
	}
	return &workspaceScheduler{pool: pool}
}

// Called with the pool locked. Satisfy the oldest eligible request, allowing
// unrelated workspaces to progress even if the head is at its local limit.
func (s *Scheduler) admit() {
	s.waiting = slices.DeleteFunc(s.waiting, func(req *slotRequest) bool {
		w, p := req.workspace, req.limits
		if s.active >= p.GlobalLimit || w.active >= p.WorkspaceLimit || !req.service && !p.Enabled && w.foreground > 0 {
			return false
		}
		s.active++
		w.active++
		if !req.service {
			w.foreground++
		}
		close(req.ready)
		return true
	})
}

func (r *Runner) queueWaitError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return core.ErrQueueTimeout
	}
	return ctx.Err()
}

func (r *Runner) acquireSlot(ctx context.Context, _ core.ToolContext) (func(), error) {
	ex, ok := executionFrom(ctx)
	if !ok && r.cfg.Scheduler == nil {
		return func() {}, nil
	}
	w := r.scheduler
	s := w.pool
	req := &slotRequest{workspace: w, limits: r.parallelism(), service: ex.Service, ready: make(chan struct{})}
	s.mu.Lock()
	s.waiting = append(s.waiting, req)
	s.admit()
	s.mu.Unlock()
	release := func() {
		s.mu.Lock()
		s.active--
		w.active--
		if !req.service {
			w.foreground--
		}
		s.admit()
		s.mu.Unlock()
	}
	select {
	case <-req.ready:
		if err := r.queueWaitError(ctx); err != nil {
			release()
			return nil, err
		}
		return release, nil
	default:
	}
	if ex.OnQueued != nil {
		ex.OnQueued()
	}
	var err error
	select {
	case <-req.ready:
		if err = r.queueWaitError(ctx); err == nil {
			return release, nil
		}
	case <-ctx.Done():
		err = r.queueWaitError(ctx)
	case <-r.lifetime.Done():
		err = os.ErrClosed
	}
	s.mu.Lock()
	index := slices.Index(s.waiting, req)
	if index >= 0 {
		s.waiting = slices.Delete(s.waiting, index, index+1)
	}
	s.mu.Unlock()
	if index < 0 {
		release()
	} // cancelled at the same instant as admission
	return nil, err
}
