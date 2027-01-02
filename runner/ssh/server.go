package ssh

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"sync"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/sshtarget"
	"github.com/superquail/quailharness/runner/local"
)

const leaseDuration = 30 * time.Second

type service struct {
	runner   *local.Runner
	meta     hello
	verify   func() bool
	journal  *journal
	ctx      context.Context
	workers  sync.WaitGroup
	mu       sync.Mutex
	sessions map[string]*lease
}
type lease struct {
	ctx    context.Context
	cancel context.CancelFunc
	timer  *time.Timer
	until  time.Time
	conn   net.Conn
}

func newService(ctx context.Context, r *local.Runner, root, identity, repo string, j *journal, verify func() bool) *service {
	return &service{ctx: ctx, runner: r, verify: verify, journal: j, sessions: make(map[string]*lease), meta: hello{Root: root, Identity: identity, Repository: repo, Generation: rand.Text(), Version: protocol, FrameLimit: maxFrame, LeaseSeconds: int(leaseDuration / time.Second), Capabilities: []string{"files", "exec", "jobs", "tty", "git-read", "checkpoints", "reconcile"}}}
}

// A reconnect can renew only its own unexpired lease. Changing connections
// fences the old transport without canceling already admitted operations.
func (s *service) attach(h hello, c net.Conn) (*lease, hello, error) {
	m := s.meta
	if h.Version != protocol || h.FrameLimit != maxFrame {
		return nil, m, core.ErrUnsupported
	}
	if h.Root != m.Root || len(h.Session) < 16 || len(h.Session) > 128 || !sshtarget.Identifier(h.NodeID) || h.Identity != "" && h.Identity != m.Identity || h.Generation != "" && (h.Generation != m.Generation || h.Repository != m.Repository) || !s.verify() {
		return nil, m, core.ErrConflict
	}
	m.NodeID = h.NodeID
	m.Session = h.Session
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.sessions[h.Session]
	if l != nil && !time.Now().Before(l.until) {
		l.cancel()
		l.conn.Close()
		l = nil
	}
	if l == nil {
		ctx, cancel := context.WithCancel(s.ctx)
		l = &lease{ctx: ctx, cancel: cancel}
		s.sessions[h.Session] = l
		l.timer = time.AfterFunc(leaseDuration, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.sessions[h.Session] != l {
				return
			}
			if left := time.Until(l.until); left > 0 {
				l.timer.Reset(left)
				return
			}
			delete(s.sessions, h.Session)
			l.cancel()
			l.conn.Close()
		})
	} else {
		l.conn.Close()
	}
	l.conn = c
	l.until = time.Now().Add(leaseDuration)
	return l, m, nil
}
func (s *service) current(l *lease, c net.Conn, renew bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.ctx.Err() != nil || l.conn != c || !time.Now().Before(l.until) {
		return false
	}
	if renew {
		l.until = time.Now().Add(leaseDuration)
	}
	return true
}
func reply(id string, value any, err error) response {
	b, e := json.Marshal(value)
	if e != nil {
		return response{ID: id, Error: errorCode(core.ErrOutcomeUnknown)}
	}
	if len(b) > maxFrame-1024 {
		return response{ID: id, Error: errorCode(core.ErrLimit)}
	}
	return response{ID: id, Data: b, Error: errorCode(err)}
}
func serve(ctx context.Context, roots map[string]*service, c net.Conn) {
	serveConnection(ctx, c, func(root string) (*service, error) {
		if s := roots[root]; s != nil {
			return s, nil
		}
		return nil, core.ErrDenied
	})
}

func serveConnection(ctx context.Context, c net.Conn, resolve func(string) (*service, error)) {
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	var writes sync.Mutex
	send := func(r response) bool {
		b, err := frame(r)
		if err != nil {
			c.Close()
			return false
		}
		writes.Lock()
		defer writes.Unlock()
		c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		n, err := c.Write(b)
		if err != nil || n != len(b) {
			c.Close()
			return false
		}
		return true
	}
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	var first request
	if readFrame(c, &first) != nil || first.Method != "hello" || first.Hello == nil || first.ID == "" || len(first.ID) > 128 {
		return
	}
	s, err := resolve(first.Hello.Root)
	if err != nil {
		send(reply(first.ID, nil, err))
		return
	}
	l, m, err := s.attach(*first.Hello, c)
	if err != nil {
		send(reply(first.ID, nil, err))
		return
	}
	if !send(reply(first.ID, m, nil)) {
		return
	}
	var mu sync.Mutex
	active := map[string]context.CancelFunc{}
	for {
		c.SetReadDeadline(time.Now().Add(leaseDuration))
		var q request
		if readFrame(c, &q) != nil || len(q.ID) == 0 || len(q.ID) > 128 || q.Hello != nil || !s.current(l, c, false) {
			return
		}
		switch q.Method {
		case "ping":
			if !m.matches(s.meta) || !s.verify() || !s.current(l, c, true) || !send(reply(q.ID, nil, nil)) {
				return
			}
			continue
		case "cancel":
			mu.Lock()
			if cancel := active[q.A]; cancel != nil {
				cancel()
			}
			mu.Unlock()
			continue
		}
		mu.Lock()
		if active[q.ID] != nil {
			mu.Unlock()
			return
		}
		if len(active) >= maxPending {
			mu.Unlock()
			send(reply(q.ID, nil, core.ErrBusy))
			continue
		}
		ctx, cancel := context.WithCancel(l.ctx)
		active[q.ID] = cancel
		mu.Unlock()
		s.workers.Go(func() {
			defer cancel()
			var r response
			if !s.current(l, c, false) || !s.verify() {
				r = reply(q.ID, nil, core.ErrConflict)
			} else {
				r = s.execute(ctx, l, m, q)
			}
			mu.Lock()
			delete(active, q.ID)
			mu.Unlock()
			send(r)
		})
	}
}
func (s *service) execute(ctx context.Context, l *lease, m hello, q request) response {
	if !m.matches(s.meta) {
		return reply(q.ID, nil, core.ErrConflict)
	}
	if err := q.permitted(m); err != nil {
		return reply(q.ID, nil, err)
	}
	if q.Ref != (core.WorkspaceRef{}) {
		return reply(q.ID, nil, core.ErrDenied)
	}
	var id, call string
	switch q.Method {
	case "run", "check":
		if q.TC == nil || q.TC.Root != m.Root || q.TC.Workspace != q.Ref {
			return reply(q.ID, nil, core.ErrDenied)
		}
		q.TC.WorkspaceEscalated = q.Escalated
		if q.Method == "run" {
			id, call = q.TC.ActionID, q.TC.CallID
			if id == "" {
				return reply(q.ID, nil, core.ErrInvalid)
			}
		}
	case "apply", "recover":
		id = q.A
		if id == "" {
			return reply(q.ID, nil, core.ErrInvalid)
		}
	case "reconcile":
		v, err := s.journal.reconcile(m, q.A)
		return reply(q.ID, v, err)
	}
	invoke := func() response {
		if ctx.Err() != nil || !s.verify() {
			return reply(q.ID, nil, core.ErrDenied)
		}
		v, err := s.dispatch(ctx, q)
		r := reply(q.ID, v, err)
		if q.Method == "run" && q.TC.Call.Tool.Name == "exec_command" {
			s.supervise(l, *q.TC, r.Data)
		}
		return r
	}
	if id == "" {
		return invoke()
	}
	return s.journal.do(m, q, id, call, invoke)
}
func (s *service) dispatch(ctx context.Context, q request) (any, error) {
	r := s.runner
	switch q.Method {
	case "root":
		return r.WorkspaceRoot(ctx, q.Ref)
	case "file-search":
		return r.SearchFiles(ctx, *q.TC, q.A)
	case "project-instructions":
		return r.ReadProjectInstructions(ctx, q.TC.Root)
	case "run":
		return r.Run(ctx, *q.TC)
	case "check":
		return r.CheckWorkspaceCommand(ctx, *q.TC)
	case "wait":
		return s.wait(ctx, q.A, q.B)
	case "git-root":
		return r.GitRoot(ctx, q.Ref)
	case "status":
		return r.GitStatus(ctx, q.Ref)
	case "diff":
		return r.GitDiff(ctx, q.Ref, q.Options)
	case "log":
		return r.GitLog(ctx, q.Ref, q.Limit)
	case "branches":
		return r.GitBranches(ctx, q.Ref)
	case "capture":
		return r.CaptureCheckpoint(ctx, q.Ref)
	case "changes":
		return r.CheckpointChanges(ctx, q.A, q.B)
	case "read":
		return r.ReadCheckpoint(ctx, q.A, q.B)
	case "between":
		return r.PlanBetween(ctx, q.A, q.B, q.C)
	case "plan":
		return r.PlanChange(ctx, q.Ref, q.A, q.B)
	case "apply", "preview":
		if q.Plan == nil {
			return nil, core.ErrInvalid
		}
		if q.Method == "preview" {
			return r.PreviewChange(ctx, *q.Plan, q.Resolutions)
		}
		return r.ApplyChange(ctx, q.Ref, *q.Plan, q.Resolutions)
	case "recover":
		return nil, r.RecoverCheckpoints(ctx, q.Ref)
	case "sets":
		return r.ChangeSets(ctx, q.Ref)
	default:
		return nil, core.ErrUnsupported
	}
}

// Bridge copies opaque framed traffic. EOF in either direction closes the
// transport. The service, not the SSH process, owns the operation lifetime.
func bridge(conn net.Conn, in io.Reader, out io.Writer) error {
	defer conn.Close()
	done := make(chan error, 2)
	go func() { _, err := io.Copy(conn, in); done <- err }()
	go func() { _, err := io.Copy(out, conn); done <- err }()
	return <-done
}
