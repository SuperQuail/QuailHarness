package ssh

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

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
	cfg := Config{Host: "127.0.0.1", Root: "/workspace"}
	for _, batch := range []bool{true, false} {
		s := serveLogin(t, serveLoginBridge)
		s.verified.Store(true)
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(knownhosts.Line([]string{s.address}, s.key)+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(s.address)
		args := []string{"-F", "none", "-p", port, "-l", "Dev", "-oUserKnownHostsFile=known_hosts", "-oGlobalKnownHostsFile=none", "-oIdentityAgent=none", "-oIdentityFile=none"}
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		if batch {
			_, err := dial(ctx, cfg, func() (io.ReadWriteCloser, error) {
				cmd := exec.Command(binary, append(args, arguments(cfg.Host)...)...)
				cmd.Dir = dir
				return startProcess(cmd, false)
			})
			if !errors.Is(err, ErrPasswordRequired) || s.attempts.Load() != 0 {
				t.Fatal("unexpected batch authentication result", err)
			}
		} else {
			cmd := exec.Command(binary, append(args, passwordArguments(cfg.Host)...)...)
			cmd.Dir = dir
			client, err := dialWithPassword(ctx, cfg, "test secret", cmd)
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
