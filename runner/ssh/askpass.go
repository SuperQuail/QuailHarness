package ssh

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/hostexec"
)

// ErrPasswordRequired signals an explicit password offer after batch authentication failed.
var ErrPasswordRequired = errors.New("SSH password required")

const askpassEnv = "QH_SSH_ASKPASS"

var passwordPrompt = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*@[a-zA-Z0-9_.:-]+'s password: ?$`)

// RunAskpass must run before normal application startup in the SSH_ASKPASS child.
func RunAskpass() {
	endpoint, ok := os.LookupEnv(askpassEnv)
	if !ok {
		return
	}
	if len(os.Args) != 2 || os.Getenv("SSH_ASKPASS_PROMPT") != "" || !passwordPrompt.MatchString(os.Args[1]) || !askpass(endpoint, os.Stdout) {
		os.Exit(1)
	}
	os.Exit(0)
}

func askpass(endpoint string, out io.Writer) bool {
	addr, token, ok := strings.Cut(endpoint, "/")
	if !ok || !strings.HasPrefix(addr, "127.0.0.1:") || token == "" {
		return false
	}
	conn, err := net.DialTimeout("tcp4", addr, time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write(binary.BigEndian.AppendUint32([]byte(token), uint32(os.Getppid()))); err != nil {
		return false
	}
	secret, err := io.ReadAll(io.LimitReader(conn, 1024))
	defer clear(secret)
	if err != nil || len(secret) < 2 || secret[len(secret)-1] != '\n' {
		return false
	}
	_, err = out.Write(secret)
	return err == nil
}

// Serve exactly one request. Closing the listener and any accepted socket
// interrupts both waits when the handshake completes or is canceled.
func serveAskpass(ctx context.Context, ln net.Listener, token string, pid int, passphrase string) {
	defer ln.Close()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	stopConn := context.AfterFunc(ctx, func() { conn.Close() })
	defer stopConn()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len(token)+4)
	if _, err := io.ReadFull(conn, got); err != nil || subtle.ConstantTimeCompare(got[:len(token)], []byte(token)) != 1 {
		return
	}
	parent := binary.BigEndian.Uint32(got[len(token):])
	if (parent == uint32(pid) || forkedSSHParent(parent, uint32(pid))) && ctx.Err() == nil {
		_, _ = io.WriteString(conn, passphrase+"\n")
	}
}

func passwordArguments(host string) []string {
	return bridgeArguments(host, "-oBatchMode=no", "-oPreferredAuthentications=password",
		"-oNumberOfPasswordPrompts=1", "-oPubkeyAuthentication=no",
		"-oKbdInteractiveAuthentication=no")
}

// Proxy processes inherit the askpass environment. Reject those routes before
// creating the token, without overriding the alias's route or trust settings.
func checkPasswordRoute(ctx context.Context, args []string) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := hostexec.CommandContext(ctx, "ssh", append([]string{"-G"}, args...)...)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	config, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || !directRoute(string(config)) {
		return core.ErrUnsupported
	}
	return nil
}

func directRoute(config string) bool {
	host := false
	for line := range strings.SplitSeq(config, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch strings.ToLower(key) {
		case "hostname":
			host = value != ""
		case "passwordauthentication":
			if strings.EqualFold(strings.TrimSpace(value), "no") {
				return false
			}
		case "proxycommand", "proxyjump":
			if !strings.EqualFold(strings.TrimSpace(value), "none") {
				return false
			}
		}
	}
	return host
}

// DialWithPassword makes one explicit alias login. Reconnect always uses batch mode.
func DialWithPassword(ctx context.Context, cfg Config, passphrase string) (*Client, error) {
	if !valid(cfg) || passphrase == "" || len(passphrase) > 1022 || strings.ContainsAny(passphrase, "\r\n\x00") {
		return nil, core.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	args := passwordArguments(cfg.Host)
	if err := checkPasswordRoute(ctx, args); err != nil {
		return nil, err
	}
	args[len(args)-1] = cfg.command()
	return dialWithPassword(ctx, cfg, passphrase, hostexec.Command("ssh", args...))
}

func dialWithPassword(ctx context.Context, cfg Config, passphrase string, cmd *exec.Cmd) (*Client, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, core.ErrUnsupported
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errAuth
	}
	token := rand.Text()
	cmd.Env = append(os.Environ(), "SSH_ASKPASS="+exe, "SSH_ASKPASS_REQUIRE=force",
		"SSH_ASKPASS_PROMPT=", "DISPLAY=qh:0", askpassEnv+"="+ln.Addr().String()+"/"+token)
	conn, err := startProcess(cmd, true)
	if err != nil {
		ln.Close()
		return nil, err
	}
	askCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveAskpass(askCtx, ln, token, cmd.Process.Pid, passphrase)
	}()
	defer func() { cancel(); <-done }()
	c := newClient(cfg)
	c.open = func() (io.ReadWriteCloser, error) { return start(cfg) }
	if err := c.handshake(ctx, conn); err != nil {
		return nil, err
	}
	return c, nil
}
