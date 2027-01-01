package ssh

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/hostexec"
	"github.com/superquail/quailharness/internal/sshtarget"
)

type Config struct {
	Host, Root, NodeID, Identity string
	// Only trusted desktop builds supply the Linux executables.
	Runners fs.FS
}
type Client struct {
	cfg    Config
	meta   hello
	open   func() (io.ReadWriteCloser, error)
	mu     sync.Mutex
	link   *link
	closed bool
	admit  func(bool) (func(error), error)
}

var _ core.WorkspaceCommandRunner = (*Client)(nil)

func (c *Client) Root() string         { return c.meta.Root }
func (c *Client) Identity() string     { return c.meta.Identity }
func (c *Client) RepositoryID() string { return c.meta.Repository }
func (c *Client) Generation() string   { return c.meta.Generation }

func valid(cfg Config) bool {
	return sshtarget.Alias(cfg.Host) && validWorkspace(cfg)
}
func validWorkspace(cfg Config) bool {
	return sshtarget.Root(cfg.Root) && sshtarget.Identifier(cfg.NodeID) && sshtarget.Identifier(cfg.Identity)
}

const bridgeCommand = `"$HOME/.local/bin/qh-runner" bridge`

func arguments(host string) []string {
	return bridgeArguments(host, "-oBatchMode=yes")
}

func bridgeArguments(host string, auth ...string) []string {
	return append(auth, "-T", "-oStrictHostKeyChecking=yes", "-oUpdateHostKeys=no", "-oForwardAgent=no", "-oForwardX11=no", "-oClearAllForwardings=yes", "-oTunnel=no", "-oPermitLocalCommand=no", "-oControlMaster=no", "-oControlPath=none", "-oRemoteCommand=none", "-oConnectTimeout=12", "-oServerAliveInterval=10", "-oServerAliveCountMax=2", "--", host, bridgeCommand)
}

type process struct {
	io.Reader
	io.Writer
	cmd  *exec.Cmd
	diag *diagnostic
	once sync.Once
}

// Match only known categories. Never return ssh stderr or the alias.
type diagnostic struct {
	reason          string
	passwordAttempt bool
}

var passwordOffered = regexp.MustCompile(`(?:permission denied|authentication failed)\s*:?\s*\(\s*(?:[\w@.-]+\s*,\s*)*password\s*[,)]`)

func (d *diagnostic) failure() error {
	switch d.reason {
	case ErrPasswordRequired.Error():
		return ErrPasswordRequired
	case errAuth.Error():
		return errAuth
	}
	return errors.New(d.reason)
}

func (d *diagnostic) Write(p []byte) (int, error) {
	text := strings.ToLower(string(p))
	switch {
	case strings.Contains(text, "host key verification failed"), strings.Contains(text, "host identification has changed"), strings.Contains(text, "strict checking"):
		d.reason = "SSH host key verification failed"
	case strings.Contains(text, "permission denied"), strings.Contains(text, "authentication failed"):
		d.reason = errAuth.Error()
		if !d.passwordAttempt && passwordOffered.MatchString(text) {
			d.reason = ErrPasswordRequired.Error()
		}
	case strings.Contains(text, "could not resolve"):
		d.reason = "SSH host resolution failed"
	case strings.Contains(text, "connection refused"):
		d.reason = "SSH connection refused"
	case strings.Contains(text, "timed out"):
		d.reason = "SSH connection timed out"
	case strings.Contains(text, "qh-runner"):
		d.reason = "SSH runner bridge or service unavailable"
	}
	return len(p), nil
}

func (p *process) Close() error {
	p.once.Do(func() {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
	})
	return nil
}
func start(cfg Config) (io.ReadWriteCloser, error) {
	args := arguments(cfg.Host)
	args[len(args)-1] = cfg.command()
	return startProcess(hostexec.Command("ssh", args...), false)
}

func startProcess(cmd *exec.Cmd, passwordAttempt bool) (io.ReadWriteCloser, error) {
	if cmd.Err != nil {
		return nil, core.ErrUnsupported
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, errRemote
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, errRemote
	}
	diag := &diagnostic{reason: "SSH runner handshake failed", passwordAttempt: passwordAttempt}
	cmd.Stderr = diag
	cmd.WaitDelay = 2 * time.Second
	if cmd.Start() != nil {
		return nil, errors.New("OpenSSH client could not start")
	}
	return &process{Reader: out, Writer: in, cmd: cmd, diag: diag}, nil
}
func Dial(ctx context.Context, cfg Config) (*Client, error) {
	c, err := dial(ctx, cfg, func() (io.ReadWriteCloser, error) { return start(cfg) })
	if errors.Is(err, ErrPasswordRequired) && checkPasswordRoute(ctx, passwordArguments(cfg.Host)) != nil {
		// Do not invite the user to enter a secret for a proxy or key-only alias.
		return nil, errAuth
	}
	return c, err
}
func dial(ctx context.Context, cfg Config, open func() (io.ReadWriteCloser, error)) (*Client, error) {
	if !valid(cfg) {
		return nil, core.ErrInvalid
	}
	c := newClient(cfg)
	c.open = open
	if err := c.Reconnect(ctx); err != nil {
		return nil, err
	}
	return c, nil
}
func newClient(cfg Config) *Client {
	return &Client{cfg: cfg, meta: hello{Version: protocol, Root: cfg.Root, Identity: cfg.Identity, NodeID: cfg.NodeID, Session: rand.Text(), FrameLimit: maxFrame}}
}
func (c *Client) Reconnect(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return os.ErrClosed
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if c.open == nil {
		return core.ErrUnsupported
	}
	conn, err := c.open()
	if err != nil {
		return err
	}
	return c.handshake(ctx, conn)
}
func (c *Client) handshake(ctx context.Context, conn io.ReadWriteCloser) error {
	if c.cfg.Runners != nil {
		if err := c.prepare(ctx, conn); err != nil {
			return err
		}
	}
	return c.hello(ctx, conn)
}

func (c *Client) hello(ctx context.Context, conn io.ReadWriteCloser) error {
	l := &link{conn: conn, done: make(chan struct{}), pending: make(map[string]chan response), send: make(chan []byte)}
	go l.read()
	go l.write()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var h hello
	err := l.call(ctx, request{Method: "hello", Hello: &c.meta}, &h)
	if err == nil && (h.Version != protocol || h.FrameLimit != maxFrame || h.Session != c.meta.Session || h.NodeID != c.meta.NodeID || h.Root != c.cfg.Root || strings.TrimSpace(h.Identity) == "" || strings.TrimSpace(h.Generation) == "" || !sshtarget.Identifier(h.Identity) || !sshtarget.Identifier(h.Generation) || !sshtarget.Identifier(h.Repository) || len(h.Capabilities) == 0 || h.LeaseSeconds < 15 || c.meta.Identity != "" && c.meta.Identity != h.Identity || c.meta.Generation != "" && (c.meta.Generation != h.Generation || c.meta.Repository != h.Repository || !slices.Equal(c.meta.Capabilities, h.Capabilities))) {
		err = core.ErrConflict
	}
	if err != nil {
		l.close()
		if p, ok := conn.(*process); ok && err == core.ErrOutcomeUnknown {
			return p.diag.failure()
		}
		return err
	}
	if c.link != nil {
		c.link.close()
	} else {
		c.meta = h
	}
	l.target = h
	l.target.Capabilities = slices.Clone(h.Capabilities)
	c.link = l
	go l.heartbeat()
	return nil
}
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.link != nil {
		c.link.close()
	}
	return nil
}
func (c *Client) call(ctx context.Context, q request, out any) (err error) {
	c.mu.Lock()
	l, closed, guard, m := c.link, c.closed, c.admit, c.meta
	c.mu.Unlock()
	if err = q.permitted(m); err != nil {
		return err
	}
	if closed || l == nil {
		return os.ErrClosed
	}
	if !l.target.matches(m) || m.NodeID != l.target.NodeID || m.Session != l.target.Session {
		return core.ErrConflict
	}
	if guard != nil {
		if q.TC != nil && (q.Escalated || q.TC.Mode != core.WorkspaceWrite && q.TC.Mode != core.ReadOnly) {
			return core.ErrDenied
		}
		finish, e := guard(q.writes())
		if e != nil {
			return e
		}
		defer func() { finish(err) }()
	}
	return l.call(ctx, q, out)
}

type link struct {
	target     hello
	cancelOnce sync.Once
	cancels    chan []byte
	conn       io.ReadWriteCloser
	once       sync.Once
	done       chan struct{}
	send       chan []byte
	mu         sync.Mutex
	pending    map[string]chan response
}

func (l *link) close() { l.once.Do(func() { close(l.done); l.conn.Close() }) }
func (l *link) read() {
	defer l.close()
	for {
		var r response
		if readFrame(l.conn, &r) != nil || r.ID == "" {
			return
		}
		l.mu.Lock()
		ch := l.pending[r.ID]
		l.mu.Unlock()
		if ch != nil {
			select {
			case ch <- r:
			default:
				return
			}
		}
	}
}

// A separate bounded lane keeps cancellation independent of the shared writer.
func (l *link) cancellations() chan []byte {
	l.cancelOnce.Do(func() { l.cancels = make(chan []byte, maxPending+1) })
	return l.cancels
}
func (l *link) write() {
	defer l.close()
	control := l.cancellations()
	for {
		var b []byte
		select {
		case b = <-control:
		default:
			select {
			case <-l.done:
				return
			case b = <-control:
			case b = <-l.send:
			}
		}
		if n, err := l.conn.Write(b); err != nil || n != len(b) {
			return
		}
	}
}
func (l *link) heartbeat() { l.heartbeatLoop(5*time.Second, 8*time.Second) }

func (l *link) heartbeatLoop(interval, timeout time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			err := l.call(ctx, request{Method: "ping"}, nil)
			cancel()
			if err != nil {
				l.close()
				return
			}
		}
	}
}
func (l *link) call(ctx context.Context, q request, out any) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	q.ID = rand.Text()
	b, err := frame(q)
	if err != nil {
		return err
	}
	ch := make(chan response, 1)
	l.mu.Lock()
	if len(l.pending) >= maxPending && q.Method != "ping" {
		l.mu.Unlock()
		return core.ErrBusy
	}
	l.pending[q.ID] = ch
	l.mu.Unlock()
	defer func() { l.mu.Lock(); delete(l.pending, q.ID); l.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-l.done:
		return core.ErrOutcomeUnknown
	case l.send <- b:
	}
	select {
	case <-ctx.Done():
		cancel, _ := frame(request{ID: rand.Text(), Method: "cancel", A: q.ID})
		select {
		case l.cancellations() <- cancel:
		default:
			// Never close a shared transport for a best-effort cancel.
		}
		return errors.Join(ctx.Err(), core.ErrOutcomeUnknown)
	case <-l.done:
		// The peer may close immediately after sending a handshake rejection.
		select {
		case r := <-ch:
			return l.decode(r, out)
		default:
			return core.ErrOutcomeUnknown
		}
	case r := <-ch:
		return l.decode(r, out)
	}
}
func (l *link) decode(r response, out any) error {
	if out != nil && len(r.Data) > 0 && string(r.Data) != "null" && json.Unmarshal(r.Data, out) != nil {
		l.close()
		return core.ErrOutcomeUnknown
	}
	return r.err()
}
