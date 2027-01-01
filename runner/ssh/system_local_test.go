package ssh

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestMain(m *testing.M) {
	RunAskpass()
	os.Exit(m.Run())
}

// Exercise a real OpenSSH executable against a disposable server and host key.
// Never load personal SSH options, identity files or agent credentials.
func TestSystemAskpassLoopback(t *testing.T) {
	binary := os.Getenv("QH_LIVE_SSH_BIN")
	if binary == "" {
		t.Skip("set QH_LIVE_SSH_BIN to a trusted OpenSSH executable")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("expected absolute OpenSSH path")
	}
	for _, mode := range []string{"batch", "manual", "bundled"} {
		cfg := Config{Host: "127.0.0.1", Root: "/workspace"}
		serve := serveLoginBridge
		if mode == "bundled" {
			data := bytes.Repeat([]byte{0, 1, 10, 13, 26, 255}, 1<<16)
			cfg.Runners = fstest.MapFS{"linux-amd64/qh-runner": {Data: data}}
			serve = func(ch gossh.Channel, exec *gossh.Request) {
				_ = exec.Reply(true, nil)
				io.WriteString(ch, "QH1 amd64 missing\n")
				line, err := bufio.NewReader(ch).ReadString('\n')
				if err != nil || line != fmt.Sprintf("%x %d\n", sha256.Sum256(data), len(data)) {
					t.Error("unexpected deployment header")
					return
				}
				io.WriteString(ch, "QH1 upload\n")
				got := make([]byte, len(data))
				if _, err := io.ReadFull(ch, got); err != nil || !bytes.Equal(data, got) {
					t.Error("OpenSSH did not preserve the runner bytes")
					return
				}
				io.WriteString(ch, "QH1 ready\n")
				serveLoginFrames(ch)
			}
		}
		s := serveLoginCommand(t, serve, nil, cfg.command())
		s.verified.Store(true)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(knownhosts.Line([]string{s.address}, s.key)+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(s.address)
		args := []string{"-F", "none", "-p", port, "-l", "Dev", "-oUserKnownHostsFile=known_hosts", "-oGlobalKnownHostsFile=none", "-oIdentityAgent=none", "-oIdentityFile=none"}
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		if mode == "batch" {
			_, err := dial(ctx, cfg, func() (io.ReadWriteCloser, error) {
				cmd := exec.Command(binary, append(args, arguments(cfg.Host)...)...)
				cmd.Dir = dir
				return startProcess(cmd, false)
			})
			if !errors.Is(err, ErrPasswordRequired) || s.attempts.Load() != 0 {
				t.Fatal("unexpected batch authentication result", err)
			}
		} else {
			args = append(args, passwordArguments(cfg.Host)...)
			args[len(args)-1] = cfg.command()
			cmd := exec.Command(binary, args...)
			cmd.Dir = dir
			client, err := dialWithPassword(ctx, cfg, "test secret", cmd)
			if mode == "bundled" {
				var pending *Installation
				if !errors.As(err, &pending) {
					t.Fatal("missing runner consent", err)
				}
				defer pending.Close()
				client, err = pending.Confirm(ctx, cfg)
			}
			if err != nil {
				t.Fatal(err)
			}
			client.Close()
			if s.attempts.Load() != 1 {
				t.Fatal("expected one credential submission")
			}
		}
		s.waitClosed(t)
	}
}
