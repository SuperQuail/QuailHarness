package ssh

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestAliasPasswordDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		line string
		want error
	}{
		{"private@host: Permission denied (publickey,password).", ErrPasswordRequired},
		{"Authentication failed (password, keyboard-interactive)", ErrPasswordRequired},
		{"Permission denied (publickey).", errAuth},
		{"Permission denied (keyboard-interactive).", errAuth},
		{"Permission denied (publickey,password-expired).", errAuth},
		{"Permission denied (publickey). Enter passphrase or password", errAuth},
	} {
		for _, retry := range []bool{false, true} {
			d := diagnostic{passwordAttempt: retry}
			d.Write([]byte(tc.line))
			want := tc.want
			if retry {
				want = errAuth
			}
			if d.failure() != want {
				t.Errorf("%q retry=%v got %v", tc.line, retry, d.failure())
			}
		}
	}
}

func TestAliasPasswordPolicy(t *testing.T) {
	args := passwordArguments("dev")
	for _, opt := range append(arguments("dev")[1:], "-oBatchMode=no", "-oPreferredAuthentications=password", "-oNumberOfPasswordPrompts=1", "-oKbdInteractiveAuthentication=no") {
		if !slices.Contains(args, opt) {
			t.Error(opt)
		}
	}
	for _, opt := range []string{"-oBatchMode=yes", "-oProxyCommand=none", "-oProxyJump=none"} {
		if slices.Contains(args, opt) {
			t.Error(opt)
		}
	}
	if !directRoute("hostname dev\r\nproxyjump none\r\n") || directRoute("") || directRoute("hostname dev\nproxyjump jump") || directRoute("hostname dev\nproxycommand ssh jump") {
		t.Fatal("unexpected route classification")
	}
	cfg := Config{Host: "dev", Root: "/repo"}
	for _, bad := range []Config{{Host: "me@dev:22", Root: "/repo"}, {Host: "-V", Root: "/repo"}, {Host: "dev", Root: "/../repo"}} {
		if _, err := DialWithPassword(t.Context(), bad, "test"); err != core.ErrInvalid {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"", "one\ntwo", "a\rb", "a\x00b"} {
		if _, err := DialWithPassword(t.Context(), cfg, bad); err != core.ErrInvalid {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := DialWithPassword(ctx, cfg, "test"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestAskpassPrompt(t *testing.T) {
	if !passwordPrompt.MatchString("me@dev.example's password: ") {
		t.Fatal("standard prompt rejected")
	}
	for _, prompt := range []string{"Password:", "Enter passphrase for key:", "sudo me@dev's password: ", "me@dev's password: \n", "Continue connecting?", "me@dev's password: echo"} {
		if passwordPrompt.MatchString(prompt) {
			t.Errorf("accepted %q", prompt)
		}
	}
}

func TestAskpassOneShot(t *testing.T) {
	for _, mode := range []string{"valid", "wrong token", "wrong parent", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			token, secret := rand.Text(), rand.Text()
			endpoint := ln.Addr().String() + "/" + token
			pid := os.Getppid()
			if mode == "wrong parent" {
				pid++
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				serveAskpass(ctx, ln, token, pid, secret)
			}()
			var out bytes.Buffer
			if mode == "cancel" {
				cancel()
			} else {
				addr := endpoint
				if mode == "wrong token" {
					addr = ln.Addr().String() + "/" + rand.Text()
				}
				ok := askpass(addr, &out)
				if mode == "valid" {
					if !ok || out.String() != secret+"\n" {
						t.Fatal("missing reply")
					}
				} else if ok || out.Len() != 0 {
					t.Fatal("unauthorized reply")
				}
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("listener leaked")
			}
			out.Reset()
			if askpass(endpoint, &out) || out.Len() != 0 {
				t.Fatal("replay succeeded")
			}
		})
	}
}
