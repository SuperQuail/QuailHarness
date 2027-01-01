package workbench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/sshtarget"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// A real SSH handshake on loopback. Only the fixed runner protocol is simulated.
func serveTestBridge(channel ssh.Channel) {
	defer channel.Close()
	for {
		var size uint32
		if binary.Read(channel, binary.BigEndian, &size) != nil || size > 1<<20 {
			return
		}
		var q struct {
			ID, Method string
			Hello      object
		}
		if json.NewDecoder(io.LimitReader(channel, int64(size))).Decode(&q) != nil {
			return
		}
		reply := object{"ID": q.ID}
		switch q.Method {
		case "hello":
			if q.Hello["Root"] != "/srv/demo" {
				reply["Error"] = core.ErrDenied.Error()
			} else {
				q.Hello["Identity"], q.Hello["Generation"] = "stable", "service-1"
				q.Hello["LeaseSeconds"], q.Hello["Capabilities"] = 30, []string{"files", "reconcile"}
				reply["Data"] = q.Hello
			}
		case "root":
			reply["Data"] = "/srv/demo"
		case "ping":
		default:
			reply["Error"] = core.ErrUnsupported.Error()
		}
		data, _ := json.Marshal(reply)
		if _, err := channel.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(data))), data...)); err != nil {
			return
		}
	}
}

func testHostKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestSSHDirectLogin(t *testing.T) {
	t.Run("manual", func(t *testing.T) { testSSHDirectLogin(t, false, false) })
	t.Run("bundled", func(t *testing.T) { testSSHDirectLogin(t, true, false) })
	t.Run("restricted", func(t *testing.T) { testSSHDirectLogin(t, true, true) })
}

func testSSHDirectLogin(t *testing.T, bundled, manual bool) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	secret := " " + rand.Text() + " "
	var attempts, bridges, uploads atomic.Int32
	auto := bundled && !manual
	var stall atomic.Bool
	waiting := make(chan struct{}, 1)
	runner := []byte("arm64 fixture\x00\n")
	signer := testHostKey(t)
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, value []byte) (*ssh.Permissions, error) {
		attempts.Add(1)
		if c.User() != "Dev" || string(value) != secret {
			return nil, errors.New("no access")
		}
		return nil, nil
	}}
	cfg.AddHostKey(signer)
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			socket, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer socket.Close()
				_ = socket.SetDeadline(time.Now().Add(30 * time.Second))
				conn, channels, requests, err := ssh.NewServerConn(socket, cfg)
				if err != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(requests)
				for ch := range channels {
					stream, reqs, err := ch.Accept()
					if err != nil {
						return
					}
					r := <-reqs
					var exec struct{ Command string }
					if r == nil || r.Type != "exec" || ssh.Unmarshal(r.Payload, &exec) != nil ||
						!auto && exec.Command != `"$HOME/.local/bin/qh-runner" bridge` ||
						auto && (!strings.HasPrefix(exec.Command, "exec /bin/sh -c ") || strings.Contains(exec.Command, "/srv/")) {
						t.Error("unexpected channel request")
						return
					}
					_ = r.Reply(true, nil)
					if auto {
						if bridges.Load() == 0 {
							io.WriteString(stream, "QH1 manual\n")
						} else {
							hash := fmt.Sprintf("%x", sha256.Sum256(runner))
							current := "managed"
							if uploads.Load() == 0 || stall.Load() {
								current = "missing"
							}
							fmt.Fprintf(stream, "QH1 arm64 %s\n", current)
							line, err := bufio.NewReader(stream).ReadString('\n')
							if err != nil {
								stream.Close()
								continue // canceled before upload
							}
							if line != fmt.Sprintf("%s %d\n", hash, len(runner)) {
								t.Error("wrong runner selected")
								return
							}
							if current == "missing" {
								io.WriteString(stream, "QH1 upload\n")
								got := make([]byte, len(runner))
								if _, err := io.ReadFull(stream, got); err != nil || !bytes.Equal(got, runner) {
									t.Error("invalid runner upload")
									return
								}
								uploads.Add(1)
								if stall.Load() {
									waiting <- struct{}{}
									_, _ = io.Copy(io.Discard, stream)
									stream.Close()
									continue
								}
							}
							io.WriteString(stream, "QH1 ready\n")
						}
					}
					bridges.Add(1)
					serveTestBridge(stream)
				}
			})
		}
	})
	defer func() { listener.Close(); wg.Wait() }()
	h := policyHost(t)
	h.window = func(string, string) error { return nil }
	if bundled {
		h.sshRunners = fstest.MapFS{"linux-arm64/qh-runner": {Data: runner}}
	}
	h.dataDir, h.life = t.TempDir(), t.Context()
	config := catalog.Config{DataDir: h.dataDir, Engine: h.engineConfig(), RequireTransport: true, RemotePolicy: h.sshPolicy, ConnectionChanged: h.sshChanged, Remote: h.dialSSH}
	h.manager, err = catalog.Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { h.clearSSHLogins(); _ = h.manager.Close() }()
	p := &probe{t: t, p: &endpoint{host: "127.0.0.1:4199", token: "offline", call: h.call}}
	target := "Dev@" + listener.Addr().String()
	input := object{"host": "127.0.0.1", "username": "Dev", "port": listener.Addr().(*net.TCPAddr).Port}
	login := object{"op": "sshLogin", "decision": "confirm", "login": input}
	p.fail(login, 403, "")
	p.ok(object{"op": "sshEnable", "decision": "confirm"})
	p.fail(object{"op": "sshLogin", "login": input}, 403, "")
	p.fail(object{"op": "bootstrap", "login": input}, 400, "")
	p.fail(object{"op": "bootstrap", "manualRunner": true}, 400, "")
	challenge := p.ok(login)
	if challenge["host"] != target || challenge["fingerprint"] != ssh.FingerprintSHA256(signer.PublicKey()) || challenge["sshLoginID"] != nil {
		t.Fatal("missing fingerprint challenge")
	}
	input["fingerprint"] = "mismatch"
	p.fail(login, 403, "主机密钥")
	input["fingerprint"] = challenge["fingerprint"]
	p.fail(login, 428, "需要密码")
	if attempts.Load() != 0 || bridges.Load() != 0 {
		t.Fatal("credential or command sent before explicit login")
	}
	input["password"] = secret
	result := p.ok(login)
	key := result["sshLoginID"].(string)
	if attempts.Load() != 1 || bridges.Load() != 0 || len(p.ok(object{"op": "bootstrap"})["workspaces"].([]any)) != 0 {
		t.Fatal("login granted directory access")
	}
	open := object{"op": "open", "host": strings.ToLower(target), "root": "/srv/demo", "permission": "read", "decision": "confirm", "sshLoginID": key}
	if manual {
		open["manualRunner"] = true
	}
	p.fail(open, 409, "已失效")
	open["host"], open["root"] = target, "/srv/denied"
	p.fail(open, 403, "根目录")
	open["root"] = "/srv/demo"
	opened := p.ok(open)
	if auto {
		offer := opened["runnerInstall"].(object)
		if offer["host"] != target || offer["root"] != open["root"] || offer["arch"] != "arm64" || uploads.Load() != 0 {
			t.Fatal("unexpected installation prompt")
		}
		p.fail(object{"op": "sshInstall", "token": "wrong", "decision": "confirm"}, 409, "已失效")
		p.fail(object{"op": "sshInstall", "token": offer["token"], "decision": "confirm", "root": "/other"}, 400, "")
		p.ok(object{"op": "sshInstall", "token": offer["token"], "decision": "cancel"})
		p.fail(object{"op": "sshInstall", "token": offer["token"], "decision": "confirm"}, 409, "已失效")
		if uploads.Load() != 0 || len(h.sshInstalls) != 0 {
			t.Fatal("cancellation uploaded or kept a pending install")
		}
		offer = p.ok(open)["runnerInstall"].(object)
		confirm := object{"op": "sshInstall", "token": offer["token"], "decision": "confirm"}
		opened = p.ok(confirm)
		p.fail(confirm, 409, "已失效")
		if uploads.Load() != 1 || len(h.sshInstalls) != 0 {
			t.Fatal("expected one confirmed upload")
		}
	}
	id := opened["id"].(string)
	p.fail(open, 409, "已失效")
	w, err := h.manager.Workspace(t.Context(), id)
	if err != nil || w.Host != target || w.NodeID != sshtarget.Node(target) || h.manager.Connection(id).State != catalog.Ready || attempts.Load() != 1 || bridges.Load() != 2 {
		t.Fatal("directory did not reuse authenticated socket", err)
	}
	p.ok(object{"op": "disconnect", "workspaceID": id})
	if err := h.manager.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"workbench.json", "ssh_known_hosts"} {
		data, err := os.ReadFile(filepath.Join(h.dataDir, name))
		if err != nil || bytes.Contains(data, []byte(strings.TrimSpace(secret))) || bytes.Contains(data, []byte(key)) {
			t.Fatal("incorrect persistent state", name, err)
		}
	}
	h.manager, err = catalog.Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	if h.manager.Connection(id).State != catalog.Unconnected || attempts.Load() != 1 {
		t.Fatal("passive restart dialed")
	}
	login["workspaceID"] = id
	p.fail(login, 400, "")
	login["login"] = object{}
	p.fail(login, 428, "需要密码")
	login["login"] = object{"password": "wrong"}
	p.fail(login, 403, "登录失败")
	login["login"] = object{"password": secret}
	retry := p.ok(login)["sshLoginID"]
	open["sshLoginID"] = retry
	p.fail(open, 409, "已失效")
	p.ok(object{"op": "reconnect", "workspaceID": id, "sshLoginID": retry, "permission": "read", "decision": "confirm", "manualRunner": manual})
	p.ok(object{"op": "disconnect", "workspaceID": id})
	pending := p.ok(login)["sshLoginID"].(string)
	session := h.sshLogins[pending].session
	p.ok(object{"op": "sshLogout", "sshLoginID": pending})
	if !session.Closed() || len(h.sshLogins) != 0 {
		t.Fatal("cancel retained authentication")
	}
	pending = p.ok(login)["sshLoginID"].(string)
	session = h.sshLogins[pending].session
	if auto {
		stall.Store(true)
		reconnect := object{"op": "reconnect", "workspaceID": id, "sshLoginID": pending, "permission": "read", "decision": "confirm"}
		offer := p.ok(reconnect)["runnerInstall"].(object)
		// A second directory can await consent independently.
		open["root"], open["sshLoginID"] = "/srv/other", p.ok(object{"op": "sshLogin", "decision": "confirm", "login": input})["sshLoginID"]
		other := p.ok(open)["runnerInstall"].(object)
		if other["token"] == offer["token"] || len(h.sshInstalls) != 2 {
			t.Fatal("independent offers not retained")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := h.sshAction(ctx, request{Op: "sshInstall", Token: offer["token"].(string), Decision: "confirm"})
			done <- err
		}()
		select {
		case <-waiting:
		case <-ctx.Done():
			t.Fatal("did not reach transfer")
		}
		p.ok(object{"op": "sshInstall", "token": other["token"], "decision": "cancel"})
		p.fail(reconnect, 409, "正在处理")
		p.ok(object{"op": "sshEnable", "decision": "disable"})
		p.ok(object{"op": "sshEnable", "decision": "confirm"})
		if err := <-done; !errors.Is(err, context.Canceled) || ctx.Err() != nil {
			t.Fatal("disable did not cancel the transfer promptly", err)
		}
		if len(h.sshAttempts) != 0 || len(h.sshInstalls) != 0 || h.sshAvailable(h.manager.Connection(id)) {
			t.Fatal("late install survived disable")
		}
	}
	p.ok(object{"op": "sshEnable", "decision": "disable"})
	if !session.Closed() || len(h.sshLogins) != 0 {
		t.Fatal("disable retained authentication")
	}
}

func TestSSHConflictingHostKeys(t *testing.T) {
	home, data := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	address := "host.example:2222"
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2222}
	first, changed := testHostKey(t).PublicKey(), testHostKey(t).PublicKey()
	for file, key := range map[string]ssh.PublicKey{
		filepath.Join(home, ".ssh", "known_hosts"): first, filepath.Join(data, "ssh_known_hosts"): changed,
	} {
		if err := os.WriteFile(file, []byte(knownhosts.Line([]string{address}, key)+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []ssh.PublicKey{first, changed} {
		keys, err := loadSSHHostKeys(data, address, ssh.FingerprintSHA256(key))
		if err != nil || keys.verify(address, remote, key) == nil || keys.unknown != nil {
			t.Fatal("a changed key was treated as new or trusted", err)
		}
	}
}
