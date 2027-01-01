package ssh

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/sshtarget"
)

var (
	errHostKey = errors.New("SSH host key verification failed")
	errAuth    = errors.New("SSH authentication failed")
	errBridge  = errors.New("SSH runner bridge or service unavailable")
)

// LoginSession owns an authenticated connection until Dial succeeds or Close runs.
type LoginSession struct {
	target string
	mu     sync.Mutex
	client *gossh.Client
	busy   bool
}

// Login verifies the server before asking the local agent for signatures.
// With an empty passphrase, only a server offering password authentication
// can trigger ErrPasswordRequired. No empty password is sent.
func Login(ctx context.Context, target, passphrase string, verify gossh.HostKeyCallback) (*LoginSession, error) {
	return login(ctx, target, passphrase, verify, openLocalAgent)
}

func login(ctx context.Context, target, passphrase string, verify gossh.HostKeyCallback, openAgent func(context.Context) (io.ReadWriteCloser, error)) (*LoginSession, error) {
	user, address, ok := sshtarget.ParseDirect(target)
	if !ok {
		return nil, core.ErrInvalid
	}
	if verify == nil {
		return nil, errHostKey
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	socket, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		var dns *net.DNSError
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case os.IsTimeout(err):
			return nil, errors.New("SSH connection timed out")
		case errors.As(err, &dns):
			return nil, errors.New("SSH host resolution failed")
		case errors.Is(err, syscall.ECONNREFUSED):
			return nil, errors.New("SSH connection refused")
		default:
			return nil, errors.New("SSH connection failed")
		}
	}
	stop := context.AfterFunc(ctx, func() { socket.Close() })
	defer stop()
	owned := true
	defer func() {
		if owned {
			socket.Close()
		}
	}()
	var rejected, verified atomic.Bool
	var needPassword bool
	var closeAgent func()
	defer func() {
		if closeAgent != nil {
			closeAgent()
		}
	}()
	cfg := &gossh.ClientConfig{
		User: user,
		Auth: []gossh.AuthMethod{gossh.PublicKeysCallback(func() ([]gossh.Signer, error) {
			if !verified.Load() || rejected.Load() || ctx.Err() != nil {
				return nil, errHostKey
			}
			sock, err := openAgent(ctx)
			if err != nil {
				return nil, nil
			}
			stop := context.AfterFunc(ctx, func() { sock.Close() })
			closeAgent = func() {
				stop()
				sock.Close()
			}
			signers, _ := agent.NewClient(sock).Signers()
			return signers, nil
		}), gossh.PasswordCallback(func() (string, error) {
			if !verified.Load() || rejected.Load() {
				return "", errHostKey
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if passphrase == "" {
				needPassword = true
				return "", ErrPasswordRequired
			}
			return passphrase, nil
		})},
		HostKeyCallback: func(_ string, remote net.Addr, key gossh.PublicKey) error {
			if verify(address, remote, key) != nil {
				rejected.Store(true)
				return errHostKey
			}
			// Pin rekeys to this connection's verified key and release the
			// caller's callback, which may hold login-specific state.
			verify = gossh.FixedHostKey(key)
			verified.Store(true)
			return nil
		},
	}
	conn, channels, requests, err := gossh.NewClientConn(socket, address, cfg)
	passphrase = ""
	clear(cfg.Auth)
	stop()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		switch {
		case rejected.Load():
			return nil, errHostKey
		case needPassword:
			return nil, ErrPasswordRequired
		case verified.Load():
			return nil, errAuth
		default:
			return nil, errors.New("SSH runner handshake failed")
		}
	}
	owned = false
	return &LoginSession{target: target, client: gossh.NewClient(conn, channels, requests)}, nil
}

// Closed reports whether this session has been closed or handed to a Client.
func (s *LoginSession) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client == nil
}

func (s *LoginSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		s.client.Close()
		s.client = nil
	}
	return nil
}

// Dial starts only the fixed bridge or desktop bootstrap. A rejection leaves the SSH login
// available for another root. Cancellation tears down even a stalled SSH request.
func (s *LoginSession) Dial(ctx context.Context, cfg Config) (*Client, error) {
	return s.dial(ctx, cfg, nil)
}

func (s *LoginSession) dial(ctx context.Context, cfg Config, install *Installation) (*Client, error) {
	if cfg.Host != s.target || cfg.NodeID != sshtarget.Node(s.target) || !validWorkspace(cfg) {
		return nil, core.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	client := s.client
	if client == nil {
		s.mu.Unlock()
		return nil, os.ErrClosed
	}
	if s.busy {
		s.mu.Unlock()
		return nil, core.ErrBusy
	}
	s.busy = true
	s.mu.Unlock()

	timeout := 25 * time.Second
	if cfg.Runners != nil {
		timeout = 150 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	c := newClient(cfg)
	var bridge *directBridge
	var err error
	if install != nil {
		bridge = install.conn.(*directBridge)
		err = install.install(ctx, c)
	} else {
		bridge, err = startBridge(client, cfg.command())
		if err == nil {
			err = c.handshake(ctx, bridge)
			if pending, ok := err.(*Installation); ok {
				pending.login = s
			}
		}
	}
	stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy = false
	if ctx.Err() != nil {
		client.Close()
		s.client = nil
		return nil, ctx.Err()
	}
	if s.client == nil {
		return nil, os.ErrClosed
	}
	if err != nil {
		if bridge == nil || errors.Is(err, core.ErrOutcomeUnknown) {
			client.Close()
			s.client = nil
			return nil, errBridge
		}
		return nil, err
	}
	s.client = nil
	bridge.owned.Store(true)
	// The peer may already have closed the channel just after replying.
	select {
	case <-c.link.done:
		client.Close()
		return nil, errBridge
	default:
		return c, nil
	}
}

type directBridge struct {
	io.Reader
	io.Writer
	session *gossh.Session
	client  *gossh.Client
	owned   atomic.Bool
}

func (b *directBridge) Close() error {
	if b.owned.Load() {
		return b.client.Close()
	}
	return b.session.Close()
}

func startBridge(client *gossh.Client, command string) (*directBridge, error) {
	session, err := client.NewSession()
	if err != nil {
		return nil, errBridge
	}
	in, inErr := session.StdinPipe()
	out, outErr := session.StdoutPipe()
	if inErr != nil || outErr != nil || session.Start(command) != nil {
		session.Close()
		return nil, errBridge
	}
	go session.Wait()
	return &directBridge{Reader: out, Writer: in, session: session, client: client}, nil
}
