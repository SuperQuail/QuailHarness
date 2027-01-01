package workbench

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/sshtarget"
	"github.com/superquail/quailharness/runner/ssh"
	xssh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Only the authenticated loopback login request contains the credentials.
// A reconnect always uses the account and address from the catalog.
type sshLoginInput struct {
	Host, Username, Password, Fingerprint string
	Port                                  int
}

type sshLoginKey struct{}
type sshAliasPasswordKey struct{}

type pendingSSHLogin struct {
	target, workspaceID string
	session             *ssh.LoginSession
	expires             time.Time
	timer               *time.Timer
}

var (
	errSSHLoginExpired = &sshProblem{http.StatusConflict, "SSH 登录已失效，请重新登录", core.ErrDenied}
	errSSHLoginFailed  = &sshProblem{http.StatusForbidden, "SSH 登录失败，请检查用户名和密码", core.ErrDenied}
	errSSHHostKey      = &sshProblem{http.StatusForbidden, "SSH 主机密钥校验失败，请核对指纹和已保存的主机密钥", core.ErrDenied}
)

func validSSHPassword(secret string) bool {
	return len(secret) <= 4096 && !strings.ContainsAny(secret, "\x00\r\n")
}

func (h *host) loginSSH(ctx context.Context, q request) (object, error) {
	if q.Decision != "confirm" {
		return nil, core.ErrDenied
	}
	in := q.Login
	if in == nil || !validSSHPassword(in.Password) || len(in.Fingerprint) > 64 {
		return nil, core.ErrInvalid
	}
	target := sshtarget.Direct(in.Host, in.Username, in.Port)
	if q.WorkspaceID != "" {
		if in.Host != "" || in.Username != "" || in.Port != 0 {
			return nil, core.ErrInvalid
		}
		w, err := h.manager.Workspace(ctx, q.WorkspaceID)
		if err != nil {
			return nil, err
		}
		target = w.Host
	}
	_, address, ok := sshtarget.ParseDirect(target)
	if !ok {
		return nil, &sshProblem{400, "请检查 SSH 主机地址、端口和用户名", core.ErrInvalid}
	}
	logins := len(h.sshLogins)
	for dest := range h.sshAttempts {
		if dest.root == "" {
			logins++
		}
	}
	if logins >= 8 {
		return nil, &sshProblem{409, "待打开目录的 SSH 登录过多，请关闭其他登录窗口后重试", core.ErrBusy}
	}
	keys, err := loadSSHHostKeys(h.dataDir, address, in.Fingerprint)
	if err != nil {
		return nil, errSSHHostKey
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var session *ssh.LoginSession
	err = h.runSSHAttempt(ctx, sshDestination{node: address}, "", func(ctx context.Context) error {
		var err error
		session, err = ssh.Login(ctx, target, in.Password, keys.verify)
		return err
	})
	provided := in.Password != ""
	in.Password = ""
	if err != nil {
		if session != nil {
			_ = session.Close()
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, sshFailure(err)
		}
		if keys.unknown != nil && in.Fingerprint == "" {
			return object{"host": target, "algorithm": keys.unknown.Type(), "fingerprint": xssh.FingerprintSHA256(keys.unknown)}, nil
		}
		switch err.Error() {
		case "SSH authentication failed":
			if !provided {
				return nil, &sshProblem{403, "SSH 密钥认证失败，请检查用户名和本机 SSH 代理", core.ErrDenied}
			}
			return nil, errSSHLoginFailed
		case "SSH host key verification failed":
			return nil, errSSHHostKey
		case "SSH runner handshake failed", "SSH connection failed":
			return nil, &sshProblem{502, "SSH 握手失败，请检查主机地址、端口和 SSH 服务", core.ErrDenied}
		}
		return nil, sshFailure(err)
	}
	if err = ctx.Err(); err != nil {
		_ = session.Close()
		return nil, sshFailure(err)
	}
	if keys.unknown != nil && keys.save() != nil {
		_ = session.Close()
		return nil, &sshProblem{500, "无法保存 SSH 主机密钥，请检查工作台状态目录", core.ErrDenied}
	}
	id := rand.Text()
	const ttl = 5 * time.Minute
	login := &pendingSSHLogin{target: target, workspaceID: q.WorkspaceID, session: session, expires: time.Now().Add(ttl)}
	if h.sshLogins == nil {
		h.sshLogins = make(map[string]*pendingSSHLogin)
	}
	h.sshLogins[id] = login
	login.timer = time.AfterFunc(ttl, func() {
		h.sshActions.Lock()
		defer h.sshActions.Unlock()
		h.releaseSSHLogin(id)
	})
	return object{"sshLoginID": id, "host": target, "expiresIn": int(ttl.Seconds())}, nil
}

// sshActions protects login ownership, cancellation and expiry.
// Once Dial succeeds the workspace owns the connection and Close is a no-op.
func (h *host) releaseSSHLogin(id string) {
	if id == "" {
		return
	}
	for _, a := range h.sshAttempts {
		if a.loginID == id {
			a.cancel()
		}
	}
	for token, p := range h.sshInstalls {
		if p.open.SSHLoginID == id {
			h.releaseSSHInstall(token)
		}
	}
	if login := h.sshLogins[id]; login != nil {
		delete(h.sshLogins, id)
		login.timer.Stop()
		_ = login.session.Close()
	}
}

func (h *host) cancelSSHAttempts() {
	for _, a := range h.sshAttempts {
		a.cancel()
	}
}

func (h *host) clearSSHLogins() {
	for token := range h.sshInstalls {
		h.releaseSSHInstall(token)
	}
	for id := range h.sshLogins {
		h.releaseSSHLogin(id)
	}
}

func (h *host) dialSSH(ctx context.Context, w catalog.Workspace) (catalog.Remote, error) {
	if !h.sshEnabled() {
		return nil, core.ErrDenied
	}
	cfg := ssh.Config{Host: w.Host, Root: w.Root, Identity: w.Identity, NodeID: w.NodeID, Runners: h.sshRunners}
	if ctx.Value(sshManualKey{}) == true {
		cfg.Runners = nil
	}
	timeout := 15 * time.Second
	if cfg.Runners != nil {
		timeout = 150 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var c *ssh.Client
	var err error
	if install, ok := ctx.Value(sshInstallKey{}).(*ssh.Installation); ok {
		c, err = install.Confirm(ctx, cfg)
	} else if login, ok := ctx.Value(sshLoginKey{}).(*pendingSSHLogin); ok {
		if login.target != w.Host || login.workspaceID != "" && login.workspaceID != w.ID {
			return nil, core.ErrDenied
		}
		c, err = login.session.Dial(ctx, cfg)
	} else if sshtarget.Alias(w.Host) {
		if input, ok := ctx.Value(sshAliasPasswordKey{}).(*sshLoginInput); ok {
			c, err = ssh.DialWithPassword(ctx, cfg, input.Password)
			input.Password = ""
		} else {
			c, err = ssh.Dial(ctx, cfg)
		}
	} else {
		return nil, core.ErrDenied
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Check both stores independently. A match in one must never override a key
// change or revocation in the other. Only the workbench's private file is writable.
type sshHostKeys struct {
	file, address, confirmed string
	checks                   []xssh.HostKeyCallback
	unknown                  xssh.PublicKey
}

func loadSSHHostKeys(dir, address, confirmed string) (*sshHostKeys, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || strings.HasPrefix(filepath.ToSlash(home), "//") || dir == "" {
		return nil, errSSHHostKey
	}
	keys := &sshHostKeys{file: filepath.Join(dir, "ssh_known_hosts"), address: address, confirmed: confirmed}
	for _, file := range []string{filepath.Join(home, ".ssh", "known_hosts"), keys.file} {
		info, err := os.Lstat(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 {
			return nil, errSSHHostKey
		}
		check, err := knownhosts.New(file)
		if err != nil {
			return nil, errSSHHostKey
		}
		keys.checks = append(keys.checks, check)
	}
	return keys, nil
}

func (k *sshHostKeys) verify(address string, remote net.Addr, key xssh.PublicKey) error {
	if address != k.address || k.confirmed != "" && k.confirmed != xssh.FingerprintSHA256(key) {
		return errSSHHostKey
	}
	known := false
	for _, check := range k.checks {
		err := check(address, remote, key)
		if err == nil {
			known = true
			continue
		}
		var mismatch *knownhosts.KeyError
		if !errors.As(err, &mismatch) || len(mismatch.Want) != 0 {
			return errSSHHostKey
		}
	}
	if known {
		return nil
	}
	if _, certificate := key.(*xssh.Certificate); certificate {
		return errSSHHostKey
	}
	if k.unknown == nil {
		k.unknown = key
	}
	if k.confirmed == "" {
		return errSSHHostKey
	}
	return nil
}

func (k *sshHostKeys) save() error {
	f, err := os.OpenFile(k.file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(knownhosts.Line([]string{k.address}, k.unknown) + "\n")
	return errors.Join(err, f.Close())
}
