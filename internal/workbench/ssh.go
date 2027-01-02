package workbench

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
	"github.com/superquail/quailharness/internal/sshtarget"
	"github.com/superquail/quailharness/runner/ssh"
)

// The native opt-in is separate from the browser launch capability. Never
// use the saved desktop preference as authority in a browser process.
func (h *host) sshConfigurable() bool { return h.window != nil && !h.sshDisabled }
func (h *host) sshEnabled() bool {
	h.sshMu.RLock()
	defer h.sshMu.RUnlock()
	return h.ssh && !h.sshDisabled
}
func (h *host) restoreSSH(s *settings.Store, o Options) {
	enabled := o.SSH
	if h.sshConfigurable() && !enabled {
		enabled, _ = s.DesktopSSH()
	}
	h.sshMu.Lock()
	h.ssh = enabled && !o.DisableSSH && !h.sshDisabled
	h.sshMu.Unlock()
	h.publish(stateChange{kind: "workspace.updated"})
}
func (h *host) sshSpace(id string, row object) {
	c := h.manager.Connection(id)
	row["sshState"], row["sshEpoch"], row["sshInFlight"], row["sshSandbox"], row["sshStop"] = c.State, c.Epoch, c.InFlight, c.Sandbox, c.Stop
	row["sshAccess"] = "read"
	if c.Access == core.WorkspaceWrite && h.sshEnabled() && (c.State == catalog.Ready || c.State == catalog.Pending) {
		row["sshAccess"] = "write"
	}
	if !h.sshAvailable(c) {
		row["unavailable"] = true
	}
}
func (h *host) sshAvailable(c catalog.Connection) bool {
	h.sshMu.RLock()
	defer h.sshMu.RUnlock()
	return h.sshAvailableLocked(c)
}
func (h *host) sshAvailableLocked(c catalog.Connection) bool {
	return h.ssh && !h.sshDisabled && c.Epoch > 0 && c.Stop != "requested" && (c.State == catalog.Ready || c.State == catalog.Pending)
}
func (h *host) sshWritable(id string) bool {
	c := h.manager.Connection(id)
	return h.allowsWrite() && h.sshAvailable(c) && c.Access == core.WorkspaceWrite && c.State == catalog.Ready
}

// Invalidation callbacks are allowed to arrive late. Re-read current state
// under the same lock as grant replacement, never invalidate by ID alone.
func (h *host) sshChanged(w catalog.Workspace) {
	h.sshMu.Lock()
	c := h.manager.Connection(w.ID)
	h.expireSSHWatchesLocked(w.ID, c)
	if !h.sshAvailableLocked(c) {
		h.online.Delete(w.ID)
		h.restores.Delete(w.ID)
		if _, ok := h.sshGrants[w.ID]; ok {
			delete(h.sshGrants, w.ID)
			h.sshRevision.Add(1)
		}
	}
	h.sshMu.Unlock()
	h.publish(stateChange{kind: "workspace.updated", workspaceID: w.ID, projectID: w.ProjectID})
}

// Direct connections require an authenticated login ID. Only an OpenSSH
// alias can answer an interactive prompt during open or reconnect.
func sshFields(q request) bool {
	want := request{Op: q.Op}
	switch q.Op {
	case "sshEnable":
		want.Decision = q.Decision
	case "sshHosts":
	case "sshLogin":
		want.Login, want.WorkspaceID, want.Decision = q.Login, q.WorkspaceID, q.Decision
	case "sshLogout":
		want.SSHLoginID = q.SSHLoginID
	case "sshInstall":
		want.Token, want.Decision = q.Token, q.Decision
	case "open":
		want.SSHLoginID, want.Login = q.SSHLoginID, q.Login
		want.ManualRunner = q.ManualRunner
		want.Host, want.Root, want.ProjectID, want.Permission, want.Decision = q.Host, q.Root, q.ProjectID, q.Permission, q.Decision
	case "reconnect":
		want.SSHLoginID, want.Login = q.SSHLoginID, q.Login
		want.ManualRunner = q.ManualRunner
		want.WorkspaceID, want.Permission, want.Decision = q.WorkspaceID, q.Permission, q.Decision
	case "sshAuthorize":
		want.WorkspaceID, want.Version, want.RouteIDs, want.Decision = q.WorkspaceID, q.Version, q.RouteIDs, q.Decision
		want.ConfigVersion, want.GrantRevision = q.ConfigVersion, q.GrantRevision
	case "sshAccess", "sshOperations", "disconnect":
		want.WorkspaceID = q.WorkspaceID
	case "sshReconcile":
		want.WorkspaceID, want.Version = q.WorkspaceID, q.Version
	default:
		return false
	}
	return reflect.DeepEqual(q, want)
}
func (h *host) sshAction(ctx context.Context, q request) (object, error) {
	if !sshFields(q) {
		return nil, core.ErrInvalid
	}
	if q.Op == "sshHosts" {
		return h.sshHosts()
	}
	// Serialize authority changes and token ownership. runSSHAttempt drops
	// the lock during authentication, runner transfers and workspace startup.
	h.sshActions.Lock()
	defer h.sshActions.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if q.Op == "sshEnable" {
		return h.enableSSH(ctx, q.Decision)
	}
	if !h.sshEnabled() {
		return nil, core.ErrDenied
	}
	if q.Op == "sshLogin" {
		return h.loginSSH(ctx, q)
	}
	if q.Op == "sshLogout" {
		h.releaseSSHLogin(q.SSHLoginID)
		return nil, nil
	}
	if q.Op == "sshInstall" {
		return h.confirmSSHInstall(ctx, q)
	}
	if q.Op == "open" || q.Op == "reconnect" {
		return h.openSSH(ctx, q)
	}
	w, err := h.manager.Workspace(ctx, q.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if w.Host == "" {
		return nil, core.ErrDenied
	}
	dest := sshDestination{w.NodeID, w.Root}
	if q.Op == "disconnect" {
		if attempt, ok := h.sshAttempts[dest]; ok {
			attempt.cancel()
		}
		for token, p := range h.sshInstalls {
			if p.dest == dest {
				h.releaseSSHInstall(token)
			}
		}
		stop, err := h.disconnectSSH(ctx, w)
		return object{"sshStop": stop}, err
	}
	if _, busy := h.sshAttempts[dest]; busy && (q.Op == "sshOperations" || q.Op == "sshReconcile") {
		return nil, sshFailure(errSSHConnecting)
	}
	c := h.manager.Connection(w.ID)
	if !h.sshAvailable(c) {
		return nil, core.ErrDenied
	}
	switch q.Op {
	case "sshAccess", "sshAuthorize":
		return h.sshAccess(w, c, q)
	case "sshOperations":
		e, err := h.manager.Engine(ctx, w.ID)
		if err != nil {
			return nil, err
		}
		ops, err := e.RemoteOperations(ctx)
		if err != nil {
			return nil, err
		}
		return object{"operations": ops}, nil
	case "sshReconcile":
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err = h.manager.Reconcile(ctx, w.ID, q.Version); err != nil {
			return nil, sshFailure(err)
		}
		return object{"sshState": h.manager.Connection(w.ID).State}, nil
	}
	return nil, core.ErrInvalid
}
func (h *host) enableSSH(ctx context.Context, decision string) (object, error) {
	if !h.sshConfigurable() {
		return nil, core.ErrDenied
	}
	if decision != "confirm" && decision != "disable" {
		return nil, core.ErrInvalid
	}
	s := h.store()
	if s == nil {
		return nil, errSettings
	}
	enable := decision == "confirm"
	if enable {
		if err := s.SetDesktopSSH(true); err != nil {
			return nil, errSettings
		}
	}
	h.sshMu.Lock()
	if !enable {
		h.cancelSSHAttempts()
		// Cached Engines bypass the HTTP entry point. Close every transport's
		// write gate before exposing disabled state or waiting on any I/O.
		h.manager.RequestRemoteStops()
		h.expireSSHWatchesLocked("", catalog.Connection{})
		h.sshGrants = nil
		h.sshRevision.Add(1)
	}
	h.ssh = enable
	h.sshMu.Unlock()
	h.publish(stateChange{kind: "workspace.updated"})
	stop := "none"
	if !enable {
		h.clearSSHLogins()
		// Revocation takes effect even if persistence or the request fails.
		persistErr := s.SetDesktopSSH(false)
		ctx = context.WithoutCancel(ctx)
		ws, err := h.manager.ListWorkspaces(ctx)
		if err != nil {
			return nil, err
		}
		results := make(chan string, len(ws))
		waiting := 0
		for _, w := range ws {
			if w.Host == "" {
				continue
			}
			waiting++
			go func() {
				state, err := h.disconnectSSH(ctx, w)
				if err != nil {
					state = "unknown"
				}
				results <- state
			}()
		}
		for range waiting {
			state := <-results
			if state == "unknown" || state == "confirmed" && stop == "none" {
				stop = state
			}
		}
		if persistErr != nil {
			return nil, errSettings
		}
	}
	return object{"sshEnabled": enable, "sshStop": stop}, nil
}
func (h *host) disconnectSSH(ctx context.Context, w catalog.Workspace) (string, error) {
	err := h.manager.Disconnect(context.WithoutCancel(ctx), w.ID)
	h.sshChanged(w)
	if errors.Is(err, core.ErrOutcomeUnknown) {
		return "unknown", nil
	}
	return h.manager.Connection(w.ID).Stop, err
}
func (h *host) openSSH(ctx context.Context, q request) (object, error) {
	if q.Decision != "confirm" || q.Permission != "read" && q.Permission != "write" {
		return nil, core.ErrDenied
	}
	access := core.ReadOnly
	if q.Permission == "write" {
		if !h.allowsWrite() {
			return nil, core.ErrDenied
		}
		access = core.WorkspaceWrite
	}
	timeout := 20 * time.Second
	if h.sshRunners != nil && !q.ManualRunner {
		timeout = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var w catalog.Workspace
	var err error
	target := q.Host
	if q.Op == "open" {
		if !sshtarget.Valid(target) || !sshtarget.Root(q.Root) {
			return nil, sshFailure(core.ErrInvalid)
		}
	} else {
		w, err = h.manager.Workspace(ctx, q.WorkspaceID)
		if err != nil {
			return nil, err
		}
		if w.Host == "" {
			return nil, core.ErrDenied
		}
		target = w.Host
	}
	if q.Login != nil {
		if !sshtarget.Alias(target) || q.SSHLoginID != "" || q.Login.Password == "" || !validSSHPassword(q.Login.Password) || *q.Login != (sshLoginInput{Password: q.Login.Password}) {
			return nil, core.ErrInvalid
		}
		defer func() { q.Login.Password = "" }()
		ctx = context.WithValue(ctx, sshAliasPasswordKey{}, q.Login)
	} else if !sshtarget.Alias(target) || q.SSHLoginID != "" {
		login := h.sshLogins[q.SSHLoginID]
		if login == nil || login.target != target || login.workspaceID != q.WorkspaceID || !time.Now().Before(login.expires) {
			return nil, errSSHLoginExpired
		}
		ctx = context.WithValue(ctx, sshLoginKey{}, login)
	}
	dest := sshDestination{sshtarget.Node(target), q.Root}
	if q.Op == "reconnect" {
		dest.root = w.Root
	}
	if q.ManualRunner {
		ctx = context.WithValue(ctx, sshManualKey{}, true)
	}
	var engine *app.Engine
	var connected bool
	err = h.runSSHAttempt(ctx, dest, q.SSHLoginID, func(ctx context.Context) error {
		var err error
		if q.Op == "open" {
			w, err = h.manager.OpenWorkspace(ctx, catalog.OpenInput{Host: target, Root: q.Root, ProjectID: q.ProjectID, Access: access})
		} else {
			err = h.manager.Connect(ctx, w.ID, access)
		}
		if err != nil {
			return err
		}
		connected = true
		engine, err = h.manager.Engine(ctx, w.ID)
		return err
	})
	if err != nil {
		if connected {
			_, _ = h.disconnectSSH(ctx, w)
		}
		var install *ssh.Installation
		if errors.As(err, &install) {
			return h.requestSSHInstall(q, install, target, dest)
		}
		if errors.Is(err, errSSHConnecting) {
			return nil, sshFailure(err)
		}
		if q.Login != nil && err.Error() == "SSH authentication failed" {
			return nil, errSSHLoginFailed
		}
		if login := h.sshLogins[q.SSHLoginID]; login != nil && login.session.Closed() {
			h.releaseSSHLogin(q.SSHLoginID)
			status, message := reason(sshFailure(err))
			return nil, &sshProblem{status, "SSH 登录已失效。" + message, err}
		}
		return nil, sshFailure(err)
	}
	h.releaseSSHLogin(q.SSHLoginID)
	h.online.Store(w.ID, engine)
	h.sshChanged(w)
	if !h.sshAvailable(h.manager.Connection(w.ID)) {
		return nil, sshFailure(core.ErrOutcomeUnknown)
	}
	if q.Op == "reconnect" {
		return object{"id": w.ID}, nil
	}
	return object{"id": w.ID, "workspaceID": w.ID, "projectID": w.ProjectID}, nil
}

// Consult the durable index just before admitting work. Reads, cancellation,
// receipt queries and stop must remain available while a result is unknown.
func sshDispatch(q request) bool {
	switch q.Op {
	case "create", "compact", "send":
		return true
	case "agentControl":
		return q.Action != "stop"
	case "runControl":
		return q.Action != "cancel"
	case "approval":
		return q.Decision != string(core.Deny)
	}
	return false
}
func (h *host) checkSSHDispatch(ctx context.Context, id string, e *app.Engine) error {
	c := h.manager.Connection(id)
	if !h.sshAvailable(c) || e == nil {
		return core.ErrDenied
	}
	if c.State == catalog.Pending {
		return core.ErrOutcomeUnknown
	}
	pending, err := e.RemotePending(ctx)
	if err != nil || pending {
		if c.InFlight == 0 {
			h.manager.SetPending(id, c.Epoch, true)
		}
		return errors.Join(core.ErrOutcomeUnknown, err)
	}
	now := h.manager.Connection(id)
	if now.Epoch != c.Epoch || now.State != catalog.Ready || !h.sshAvailable(now) {
		return core.ErrDenied
	}
	return nil
}
func (h *host) runnerAction(ctx context.Context, q request) (object, error) {
	w, err := h.manager.Workspace(ctx, q.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if w.Host == "" {
		return h.runner(ctx, q)
	}
	terminalWrite := q.Op == "terminal" && (q.Action == "start" || q.Action == "input")
	if terminalWrite || q.Op == "inspect" && (q.Action == "snapshot" || q.Action == "previewRestore" || q.Action == "restore") {
		if h.manager.Connection(w.ID).State == catalog.Pending {
			return nil, core.ErrOutcomeUnknown
		}
		if !h.sshWritable(w.ID) {
			return nil, core.ErrDenied
		}
		e, err := h.manager.Engine(ctx, w.ID)
		if err != nil {
			return nil, err
		}
		if err = h.checkSSHDispatch(ctx, w.ID, e); err != nil {
			return nil, err
		}
		if terminalWrite && !h.manager.Connection(w.ID).Sandbox {
			return nil, sshFailure(core.ErrSandboxUnavailable)
		}
	}
	epoch := h.manager.Connection(w.ID).Epoch
	out, err := h.runner(ctx, q)
	if q.Op == "terminal" && q.Action != "output" || q.Action == "restore" {
		pending := errors.Is(err, core.ErrOutcomeUnknown)
		// A successful stop RPC confirms only receipt of the request. Publish
		// the dispatch fence immediately, even if no further input is sent.
		if q.Op == "terminal" && q.Action == "stop" && err == nil {
			e, lookupErr := h.manager.Engine(ctx, w.ID)
			pending = lookupErr != nil || e == nil
			if !pending {
				active, readErr := e.RemotePending(ctx)
				pending = active || readErr != nil
			}
		}
		if pending {
			h.manager.SetPending(w.ID, epoch, true)
		}
		h.sshChanged(w)
	}
	return out, err
}

type sshProblem struct {
	status  int
	message string
	cause   error
}

func (e *sshProblem) Error() string { return e.message }
func (e *sshProblem) Unwrap() error { return e.cause }
func sshFailure(err error) error {
	status, text := http.StatusBadGateway, "SSH 连接失败，请检查 OpenSSH 配置、网络和远端 qh-runner 服务"
	switch {
	case errors.Is(err, ssh.ErrPasswordRequired):
		status, text = http.StatusPreconditionRequired, "SSH 需要密码"
	case errors.Is(err, ssh.ErrRunnerPlatform):
		text = "内置 qh-runner 仅支持 Linux x64 和 ARM64"
	case errors.Is(err, ssh.ErrRunnerBundle):
		text = "缺少内置 qh-runner，请重新安装桌面端"
	case errors.Is(err, ssh.ErrRunnerTools):
		text = "远端缺少 qh-runner 部署工具，请检查 coreutils 和 sha256sum"
	case errors.Is(err, ssh.ErrRunnerChanged):
		status, text = 409, "远端 qh-runner 已变更，请核对安装文件和摘要"
	case errors.Is(err, ssh.ErrRunnerPath):
		text = "无法安装 qh-runner，请检查 ~/.local/bin 权限和符号链接"
	case errors.Is(err, ssh.ErrRunnerChecksum):
		text = "qh-runner 校验失败，未替换远端程序"
	case errors.Is(err, ssh.ErrRunnerUpload):
		text = "qh-runner 传输失败，请检查连接和远端磁盘空间"
	case errors.Is(err, ssh.ErrRunnerStartup):
		text = "qh-runner 启动失败，请检查远端架构和执行权限"
	case errors.Is(err, errSSHConnecting):
		status, text = 409, "此 SSH 连接正在处理，请稍后重试"
	case errors.Is(err, core.ErrBusy):
		status, text = 409, "qh-runner 正在使用该目录，请先断开已有连接或检查手动服务"
	case errors.Is(err, core.ErrConflict):
		status, text = 409, "SSH 目标身份、仓库或协议不一致，请核对远端目录和 qh-runner 版本"
	case errors.Is(err, core.ErrOutcomeUnknown):
		status, text = 409, "SSH 连接中断，结果待核对，请检查 qh-runner 服务后手动重连"
	case errors.Is(err, core.ErrSandboxUnavailable):
		status, text = 403, "远端命令需要沙箱，请安装并启用 bwrap 后重新连接"
	case errors.Is(err, core.ErrInvalid):
		status, text = 400, "请检查 SSH 别名和 Linux 绝对路径"
	case errors.Is(err, core.ErrDenied):
		status, text = 403, "请检查远端目录授权和 qh-runner 允许的根目录"
	case errors.Is(err, core.ErrUnsupported):
		text = "请安装系统 OpenSSH，并检查远端 qh-runner 能力和协议版本"
	case errors.Is(err, context.DeadlineExceeded), err.Error() == "SSH connection timed out":
		text = "SSH 连接超时，请检查网络和跳板配置"
	case err.Error() == "SSH host key verification failed":
		text = "SSH 主机密钥未通过验证，请通过可信渠道核对指纹后更新 known_hosts"
	case err.Error() == "SSH authentication failed":
		text = "SSH 认证失败，请检查非交互密钥认证与密钥代理"
	case err.Error() == "SSH host resolution failed":
		text = "SSH 主机解析失败，请检查别名和网络"
	case err.Error() == "SSH connection refused":
		text = "SSH 连接被拒绝，请检查主机和端口"
	case err.Error() == "OpenSSH client could not start":
		text = "无法启动 OpenSSH，请检查系统安装和 PATH"
	case err.Error() == "SSH runner bridge or service unavailable", err.Error() == "SSH runner handshake failed":
		text = "请按部署说明检查 qh-runner bridge、服务状态和协议版本"
	}
	return &sshProblem{status, text, err}
}
