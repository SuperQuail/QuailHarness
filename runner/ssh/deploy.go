package ssh

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

//go:embed deploy.sh
var deploymentScript string

func (cfg Config) command() string {
	if cfg.Runners == nil {
		return bridgeCommand
	}
	// Only the embedded script goes through the remote shell. Neither the
	// workspace path nor any data supplied by the peer is interpolated here.
	return "exec /bin/sh -c '" + strings.ReplaceAll(deploymentScript, "'", `'"'"'`) + "'"
}

var (
	ErrRunnerPlatform = errors.New("unsupported Linux runner platform")
	ErrRunnerTools    = errors.New("missing Linux runner deployment tools")
	ErrRunnerPath     = errors.New("invalid Linux runner installation path")
	ErrRunnerChanged  = errors.New("managed runner was modified")
	ErrRunnerChecksum = errors.New("runner upload checksum mismatch")
	ErrRunnerUpload   = errors.New("runner transfer failed")
	ErrRunnerStartup  = errors.New("bundled runner failed to start")
	ErrRunnerBundle   = errors.New("missing bundled Linux runner")
)

// Installation owns a paused authenticated channel. The host must either
// confirm or close it. No credentials, commands or arbitrary uploads are accepted.
type Installation struct {
	arch  string
	cfg   Config
	conn  io.ReadWriteCloser
	login *LoginSession
}

func (i *Installation) Error() string { return "runner installation requires confirmation" }
func (i *Installation) Arch() string  { return i.arch }

func (i *Installation) Close() error {
	if i.conn == nil {
		return nil
	}
	conn := i.conn
	i.conn = nil
	return conn.Close()
}

// Confirm resumes on the exact channel that reported the missing runner.
func (i *Installation) Confirm(ctx context.Context, cfg Config) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if i.conn == nil || cfg.Host != i.cfg.Host || cfg.Root != i.cfg.Root ||
		cfg.NodeID != i.cfg.NodeID || cfg.Identity != i.cfg.Identity {
		return nil, core.ErrDenied
	}
	if i.login != nil {
		return i.login.dial(ctx, i.cfg, i)
	}
	c := newClient(i.cfg)
	c.open = func() (io.ReadWriteCloser, error) { return start(c.cfg) }
	if err := i.install(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}

func (i *Installation) install(ctx context.Context, c *Client) error {
	conn := i.conn
	i.conn = nil
	if err := c.syncRunner(ctx, conn, i.arch); err != nil {
		return err
	}
	return c.hello(ctx, conn)
}

// Read one bounded response. Each stage waits for the client before sending
// anything else, so the next stage starts at a clean byte boundary.
func deploymentReply(conn io.Reader) (string, error) {
	line, err := bufio.NewReaderSize(conn, 128).ReadSlice('\n')
	if err != nil || !strings.HasPrefix(string(line), "QH1 ") {
		return "", ErrRunnerUpload
	}
	status := string(line[4 : len(line)-1])
	switch status {
	case "platform":
		return "", ErrRunnerPlatform
	case "tools":
		return "", ErrRunnerTools
	case "path":
		return "", ErrRunnerPath
	case "changed":
		return "", ErrRunnerChanged
	case "checksum":
		return "", ErrRunnerChecksum
	case "transfer":
		return "", ErrRunnerUpload
	case "startup":
		return "", ErrRunnerStartup
	}
	return status, nil
}

func (c *Client) prepare(ctx context.Context, conn io.ReadWriteCloser) error {
	probe, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	stop := context.AfterFunc(probe, func() { conn.Close() })
	status, err := deploymentReply(conn)
	stop()
	if probe.Err() != nil {
		conn.Close()
		return probe.Err()
	}
	if err != nil {
		conn.Close()
		if p, ok := conn.(*process); ok && err == ErrRunnerUpload {
			return p.diag.failure()
		}
		return err
	}
	if status == "manual" {
		return nil
	}
	arch, current, _ := strings.Cut(status, " ")
	if arch != "amd64" && arch != "arm64" {
		conn.Close()
		return ErrRunnerPlatform
	}
	if current == "missing" {
		if file, err := fs.Stat(c.cfg.Runners, "linux-"+arch+"/qh-runner"); err != nil || !file.Mode().IsRegular() || file.Size() == 0 {
			conn.Close()
			return ErrRunnerBundle
		}
		return &Installation{arch: arch, cfg: c.cfg, conn: conn}
	}
	if current != "managed" {
		conn.Close()
		return ErrRunnerChanged
	}
	return c.syncRunner(ctx, conn, arch)
}

func (c *Client) syncRunner(ctx context.Context, conn io.ReadWriteCloser, arch string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer func() {
		stop()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			conn.Close()
		}
	}()
	data, err := fs.ReadFile(c.cfg.Runners, "linux-"+arch+"/qh-runner")
	if err != nil || len(data) == 0 {
		return ErrRunnerBundle
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if _, err := fmt.Fprintf(conn, "%s %d\n", digest, len(data)); err != nil {
		return ErrRunnerUpload
	}
	status, err := deploymentReply(conn)
	if err != nil {
		return err
	}
	if status == "upload" {
		if n, err := conn.Write(data); err != nil || n != len(data) {
			return ErrRunnerUpload
		}
		status, err = deploymentReply(conn)
		if err != nil {
			return err
		}
	}
	if status != "ready" {
		return ErrRunnerUpload
	}
	return nil
}
