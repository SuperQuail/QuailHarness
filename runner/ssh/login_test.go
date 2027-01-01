package ssh

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/sshtarget"
)

type loginServer struct {
	address  string
	key      gossh.PublicKey
	verified atomic.Bool
	attempts atomic.Int32
	done     chan struct{}
}

func (s *loginServer) verify(address string, remote net.Addr, key gossh.PublicKey) error {
	if address != s.address || remote.String() != s.address || !bytes.Equal(key.Marshal(), s.key.Marshal()) {
		return errors.New("unexpected endpoint or key")
	}
	s.verified.Store(true)
	return nil
}

func (s *loginServer) config() Config {
	target := "Dev@" + s.address
	return Config{Host: target, Root: "/workspace", NodeID: sshtarget.Node(target)}
}

func (s *loginServer) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
		t.Fatal("SSH socket still open")
	}
}

// Accept exactly one TCP connection, with any number of successive bridges.
func serveLogin(t *testing.T, serve func(gossh.Channel, *gossh.Request)) *loginServer {
	return serveLoginWithKey(t, serve, nil)
}

func serveLoginWithKey(t *testing.T, serve func(gossh.Channel, *gossh.Request), public gossh.PublicKey) *loginServer {
	return serveLoginCommand(t, serve, public, bridgeCommand)
}

func serveLoginCommand(t *testing.T, serve func(gossh.Channel, *gossh.Request), public gossh.PublicKey, command string) *loginServer {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := gossh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &loginServer{address: listener.Addr().String(), key: signer.PublicKey(), done: make(chan struct{})}
	cfg := &gossh.ServerConfig{PasswordCallback: func(meta gossh.ConnMetadata, secret []byte) (*gossh.Permissions, error) {
		s.attempts.Add(1)
		if !s.verified.Load() {
			t.Error("credentials received before key verification")
		}
		if meta.User() != "Dev" || string(secret) != "test secret" {
			return nil, errors.New("private authentication diagnostic")
		}
		return nil, nil
	}}
	if public != nil {
		cfg.PublicKeyCallback = func(meta gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
			if meta.User() != "Dev" || !bytes.Equal(public.Marshal(), key.Marshal()) {
				return nil, errAuth
			}
			return nil, nil
		}
	}
	cfg.AddHostKey(signer)
	t.Cleanup(func() {
		listener.Close()
		s.waitClosed(t)
	})
	go func() {
		defer close(s.done)
		socket, err := listener.Accept()
		if err != nil {
			return
		}
		defer socket.Close()
		_ = socket.SetDeadline(time.Now().Add(8 * time.Second))
		conn, channels, requests, err := gossh.NewServerConn(socket, cfg)
		if err != nil {
			return
		}
		defer conn.Close()
		go gossh.DiscardRequests(requests)
		for incoming := range channels {
			if incoming.ChannelType() != "session" || serve == nil {
				t.Error("unexpected SSH channel")
				return
			}
			ch, reqs, err := incoming.Accept()
			if err != nil {
				return
			}
			r := <-reqs
			var exec struct{ Command string }
			if r == nil || r.Type != "exec" || gossh.Unmarshal(r.Payload, &exec) != nil || exec.Command != command {
				t.Error("expected only the fixed runner command")
				return
			}
			serve(ch, r)
			ch.Close()
		}
	}()
	return s
}

func TestLoginHandshakeCancellation(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := Login(ctx, "Dev@"+listener.Addr().String(), "test secret", func(string, net.Addr, gossh.PublicKey) error {
			return errors.New("unexpected host key")
		})
		result <- err
	}()
	_ = listener.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
	socket, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	_ = socket.SetDeadline(time.Now().Add(3 * time.Second))
	reader := bufio.NewReader(socket)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stalled SSH handshake ignored cancellation")
	}
	if _, err := reader.ReadByte(); err == nil || os.IsTimeout(err) {
		t.Fatal("canceled login left socket open")
	}
}

func TestLoginAgentBeforePassword(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := gossh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	for _, available := range []bool{true, false} {
		s := serveLoginWithKey(t, nil, key)
		ring := agent.NewKeyring()
		if available {
			if err := ring.Add(agent.AddedKey{PrivateKey: private}); err != nil {
				t.Fatal(err)
			}
		}
		session, err := login(t.Context(), s.config().Host, "", s.verify, func(context.Context) (io.ReadWriteCloser, error) {
			if !s.verified.Load() {
				t.Fatal("agent consulted before key verification")
			}
			a, b := net.Pipe()
			go func() { defer b.Close(); _ = agent.ServeAgent(ring, b) }()
			return a, nil
		})
		if available {
			if err != nil || session == nil {
				t.Fatal("agent authentication failed", err)
			}
			session.Close()
		} else if !errors.Is(err, ErrPasswordRequired) {
			t.Fatal("empty agent did not prompt", err)
		}
		s.waitClosed(t)
		if s.attempts.Load() != 0 {
			t.Fatal("unexpected credential submission")
		}
	}
}

func TestLoginPromptsOnlyAfterHostVerification(t *testing.T) {
	s := serveLogin(t, nil)
	login, err := Login(t.Context(), s.config().Host, "", s.verify)
	if login != nil || !errors.Is(err, ErrPasswordRequired) || !s.verified.Load() || s.attempts.Load() != 0 {
		t.Fatal("expected an interactive prompt before any password attempt", err)
	}
	s.waitClosed(t)
}

func TestLoginVerification(t *testing.T) {
	for _, reject := range []bool{true, false} {
		s := serveLogin(t, nil)
		verify := s.verify
		want := "SSH authentication failed"
		if reject {
			want = "SSH host key verification failed"
			verify = func(string, net.Addr, gossh.PublicKey) error { return errors.New("private verifier diagnostic") }
		}
		login, err := Login(t.Context(), s.config().Host, "invalid secret", verify)
		if login != nil || err == nil || err.Error() != want {
			t.Fatalf("want %q, got %v", want, err)
		}
		s.waitClosed(t)
		if reject && s.attempts.Load() != 0 || !reject && s.attempts.Load() != 1 {
			t.Fatalf("reject=%t, authentication attempts=%d", reject, s.attempts.Load())
		}
	}
}

func TestLoginCloseBeforeDial(t *testing.T) {
	s := serveLogin(t, nil)
	cfg := s.config()
	if _, err := Login(t.Context(), cfg.Host, "test secret", nil); err == nil || err.Error() != "SSH host key verification failed" {
		t.Fatal(err)
	}
	login, err := Login(t.Context(), cfg.Host, "test secret", s.verify)
	if err != nil {
		t.Fatal(err)
	}
	if login.Close() != nil || login.Close() != nil || !login.Closed() {
		t.Fatal("expected idempotent close")
	}
	s.waitClosed(t)
}

func serveLoginBridge(ch gossh.Channel, exec *gossh.Request) {
	_ = exec.Reply(true, nil)
	serveLoginFrames(ch)
}

func serveLoginFrames(ch gossh.Channel) {
	for {
		var q request
		if readFrame(ch, &q) != nil {
			return
		}
		resp := reply(q.ID, nil, nil)
		if q.Method == "hello" {
			h := *q.Hello
			h.Identity, h.Generation = "id", "generation"
			h.LeaseSeconds, h.Capabilities = 30, []string{"ping"}
			resp = reply(q.ID, h, nil)
			if h.Root == "/denied" {
				resp = reply(q.ID, nil, core.ErrDenied)
			}
		}
		data, _ := frame(resp)
		if _, err := ch.Write(data); err != nil {
			return
		}
	}
}

func TestLoginBridgeOwnership(t *testing.T) {
	s := serveLogin(t, serveLoginBridge)
	cfg := s.config()
	if valid(cfg) {
		t.Fatal("direct address accepted as alias")
	}
	if _, err := Dial(t.Context(), cfg); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	login, err := Login(ctx, cfg.Host, "test secret", s.verify)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer login.Close()
	for _, bad := range []Config{
		{Host: "dev@" + s.address, NodeID: cfg.NodeID, Root: cfg.Root},
		{Host: cfg.Host, NodeID: "other", Root: cfg.Root},
		{Host: cfg.Host, NodeID: cfg.NodeID, Root: "/"},
		{Host: cfg.Host, NodeID: cfg.NodeID, Root: cfg.Root, Identity: "bad\n"},
	} {
		if _, err := login.Dial(t.Context(), bad); !errors.Is(err, core.ErrInvalid) {
			t.Fatal(err)
		}
	}
	denied := cfg
	denied.Root = "/denied"
	if _, err := login.Dial(t.Context(), denied); !errors.Is(err, core.ErrDenied) || login.Closed() {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	client, err := login.Dial(ctx, cfg)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if !login.Closed() || login.Close() != nil || s.attempts.Load() != 1 {
		t.Fatal("login ownership did not transfer exactly once")
	}
	if _, err := login.Dial(t.Context(), cfg); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if err := client.Reconnect(t.Context()); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
	if err := client.link.call(t.Context(), request{Method: "ping"}, nil); err != nil {
		t.Fatal(err)
	}
	client.Close()
	s.waitClosed(t)
}

func TestLoginBridgeFailure(t *testing.T) {
	for _, phase := range []string{"missing", "rejected", "exec", "hello"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := serveLogin(t, func(ch gossh.Channel, exec *gossh.Request) {
				switch phase {
				case "rejected":
					_ = exec.Reply(false, nil)
					return
				case "missing":
					_ = exec.Reply(true, nil)
					_, _ = ch.Stderr().Write([]byte("private shell diagnostic"))
					return
				case "hello":
					_ = exec.Reply(true, nil)
					var q request
					if readFrame(ch, &q) != nil {
						t.Error("missing hello")
					}
				}
				cancel()
				var b [1]byte
				_, _ = ch.Read(b[:])
			})
			login, err := Login(ctx, s.config().Host, "test secret", s.verify)
			if err != nil {
				t.Fatal(err)
			}
			defer login.Close()
			_, err = login.Dial(ctx, s.config())
			if phase == "missing" || phase == "rejected" {
				if err == nil || err.Error() != "SSH runner bridge or service unavailable" {
					t.Fatal(err)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if !login.Closed() {
				t.Fatal("failed transport still active")
			}
			s.waitClosed(t)
		})
	}
}
