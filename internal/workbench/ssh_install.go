package workbench

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/ssh"
)

type sshInstallKey struct{}
type sshManualKey struct{}

// Use the catalog node key for a directory and the canonical host:port for
// initial logins (empty root), which share a host-key decision.
type sshDestination struct{ node, root string }
type sshAttempt struct {
	loginID string
	cancel  context.CancelFunc
}

type pendingSSHInstall struct {
	dest    sshDestination
	open    request
	runner  *ssh.Installation
	expires time.Time
	timer   *time.Timer
}

var errSSHConnecting = errors.New("SSH connection already in progress")

// Called with sshActions held. Reserve the target and any direct login, then
// let unrelated requests and revocations proceed during network I/O. A
// canceled attempt keeps its reservation until its transport has unwound.
func (h *host) runSSHAttempt(ctx context.Context, dest sshDestination, loginID string, run func(context.Context) error) error {
	if _, busy := h.sshAttempts[dest]; busy {
		return errSSHConnecting
	}
	for _, a := range h.sshAttempts {
		if loginID != "" && a.loginID == loginID {
			return errSSHConnecting
		}
	}
	for _, p := range h.sshInstalls {
		if p.dest == dest || loginID != "" && p.open.SSHLoginID == loginID {
			return errSSHConnecting
		}
	}
	if h.sshAttempts == nil {
		h.sshAttempts = make(map[sshDestination]sshAttempt)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h.sshAttempts[dest] = sshAttempt{loginID, cancel}
	defer delete(h.sshAttempts, dest)
	err := func() error {
		h.sshActions.Unlock()
		defer h.sshActions.Lock()
		return run(ctx)
	}()
	if ctx.Err() != nil {
		var pending *ssh.Installation
		if errors.As(err, &pending) {
			pending.Close()
		}
		return ctx.Err()
	}
	return err
}

// Bind each decision to one paused channel, target and set of permissions.
// An alias credential has already been consumed at this point.
func (h *host) requestSSHInstall(q request, runner *ssh.Installation, target string, dest sshDestination) (object, error) {
	if h.sshRunners == nil || q.ManualRunner || len(h.sshInstalls) >= 8 {
		runner.Close()
		return nil, &sshProblem{409, "请先完成已有的 qh-runner 安装确认", core.ErrBusy}
	}
	q.Login = nil
	const ttl = 2 * time.Minute
	token := rand.Text()
	p := &pendingSSHInstall{dest: dest, open: q, runner: runner, expires: time.Now().Add(ttl)}
	if h.sshInstalls == nil {
		h.sshInstalls = make(map[string]*pendingSSHInstall)
	}
	h.sshInstalls[token] = p
	p.timer = time.AfterFunc(ttl, func() {
		h.sshActions.Lock()
		defer h.sshActions.Unlock()
		h.releaseSSHInstall(token)
	})
	return object{"runnerInstall": object{"token": token, "arch": runner.Arch(), "host": target, "root": dest.root}}, nil
}

func (h *host) takeSSHInstall(token string) *pendingSSHInstall {
	p := h.sshInstalls[token]
	if p != nil {
		delete(h.sshInstalls, token)
		p.timer.Stop()
	}
	return p
}

func (h *host) releaseSSHInstall(token string) {
	if p := h.takeSSHInstall(token); p != nil {
		p.runner.Close()
	}
}

func (h *host) confirmSSHInstall(ctx context.Context, q request) (object, error) {
	if q.Decision != "confirm" && q.Decision != "cancel" {
		return nil, core.ErrInvalid
	}
	p := h.takeSSHInstall(q.Token)
	if p == nil {
		return nil, errSSHLoginExpired
	}
	defer p.runner.Close()
	if q.Decision == "cancel" {
		return object{}, nil
	}
	if !time.Now().Before(p.expires) {
		return nil, errSSHLoginExpired
	}
	return h.openSSH(context.WithValue(ctx, sshInstallKey{}, p.runner), p.open)
}
