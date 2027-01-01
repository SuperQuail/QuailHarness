package workbench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/asr"
	"github.com/superquail/quailharness/internal/providerhttp"
	"github.com/superquail/quailharness/internal/settings"
	"github.com/superquail/quailharness/runner/local"
)

// errWindow is the only reason a native window failure may report. The window
// host knows the real address and token, and neither may reach the browser.
var errWindow = errors.New("原生窗口暂不可用")

// errSettings reports a settings request the host cannot serve right now.
var errSettings = errors.New("设置当前不可用，请关闭其他窗口后重试")

var errMissingShell = errors.New("未找到所选命令环境，请在「设置 → 通用」更换或安装")
var errWSLTerminal = errors.New("内置终端无法在工作区沙箱中运行 WSL，请在「设置 → 通用」选择 Git Bash 或 PowerShell")
var errTerminalSandbox = errors.New("所选命令环境无法在工作区沙箱中启动，请在「设置 → 通用」更换，或在系统终端执行")

// windowSections lists the settings pages the native window may open.
var windowSections = []string{"general", "context", "model", "voice", "agent", "environment", "platform"}

// windowActions are the only native actions a request may trigger.
var windowActions = []string{"main.close", "main.minimize", "main.maximize", "main.drag", "settings.open", "settings.close", "settings.minimize", "settings.maximize", "settings.drag"}

// window forwards one allow-listed action to the native window host. The
// browser launch path leaves Options.Window nil, so no page can drive a window
// that does not exist.
func (h *host) windowAction(action, section string) (object, error) {
	if h.window == nil || !slices.Contains(windowActions, action) {
		return nil, core.ErrDenied
	}
	if section != "" && !slices.Contains(windowSections, section) {
		return nil, core.ErrInvalid
	}
	if action == "settings.open" && section == "" {
		return nil, core.ErrInvalid
	}
	// A main-window action never addresses a settings page.
	if strings.HasPrefix(action, "main.") && section != "" {
		return nil, core.ErrInvalid
	}
	if err := h.window(action, section); err != nil {
		return nil, errWindow
	}
	return object{"action": action, "section": section}, nil
}

func (h *host) setSettings(s *settings.Store) {
	h.mu.Lock()
	h.settings = s
	h.mu.Unlock()
}

// store returns the settings store once Serve has opened it.
func (h *host) store() *settings.Store {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.settings
}

// Read on demand so concurrent saves cannot publish labels out of order.
func (h *host) refreshLabel() string {
	models := h.models()
	return models.label(models.selected)
}

// maxPermission is the host ceiling, independent of the saved preference.
func (h *host) maxPermission() string {
	return permissionName(h.mode)
}

// botModel is the model of the global Bot for its next turn. Demo mode never
// leaves the offline model; otherwise the store follows the saved default, so a
// saved change applies to the next turn without a restart.
func (h *host) botModel() core.LanguageModel {
	if h.demo {
		return h.fallback
	}
	return &botChat{host: h}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// settingsState is the answer every settings request returns. Credentials stay
// in the store: only credential identifiers travel with the public descriptors.
func (h *host) settingsState(ctx context.Context, snap settings.Snapshot) (object, error) {
	projects, err := h.manager.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]object, 0, len(projects))
	for _, p := range projects {
		rows = append(rows, object{"id": p.ID, "name": p.Name})
	}
	configured := snap.Configured
	if configured == nil {
		configured = []string{}
	}
	adapters := make([]object, 0)
	for _, d := range asr.List() {
		service := object{
			"id": d.ID, "name": d.Name, "kind": "asr", "description": d.Description,
			"maxSeconds": d.MaxSeconds, "captureSeconds": maxCaptureSeconds, "secretKey": d.SecretKey(),
		}
		if p := snap.Document.Catalog.SharedASRProvider(d, configured); p != nil {
			service["sharedProvider"] = p.Name
		}
		adapters = append(adapters, service)
	}
	models := h.catalog(snap.Document.Catalog)
	out := object{
		"version":        snap.Version,
		"document":       snap.Document,
		"configured":     configured,
		"signedIn":       snap.SignedIn,
		"presets":        settings.BuiltinPresets(),
		"speechAdapters": adapters,
		"maxPermission":  h.maxPermission(),
		"demo":           h.demo,
		"model":          models.label(models.selected),
		"projects":       rows,
	}
	if store := h.store(); store != nil && store.SecretsEphemeral() {
		out["temporarySecrets"] = true
	}
	if runtime.GOOS == "windows" {
		p := snap.Document.Preferences
		shell, available := local.EnvironmentWindowsShell(p.WindowsShell, h.manager.LocalPreferences().Environment)
		out["shellStatus"] = object{"shell": shell, "available": available}
	}
	return out, nil
}

func (h *host) settingsGet(ctx context.Context) (object, error) {
	store := h.store()
	if store == nil {
		return nil, errSettings
	}
	return h.settingsState(ctx, store.Snapshot())
}

func (h *host) localPreferences() local.Preferences {
	if store := h.store(); store != nil {
		return store.LocalPreferences()
	}
	return settings.DefaultEnvironment().LocalPreferences()
}

func (h *host) inspectEnvironment(ctx context.Context) (object, error) {
	cfg := h.manager.LocalPreferences().Environment
	info, err := local.InspectEnvironment("", cfg)
	if err != nil {
		return nil, err
	}
	return object{"tools": info.Tools, "paths": info.Paths}, nil
}

// settingsSave stores one document. A stale version is reported as a conflict
// so the window reloads instead of overwriting a change it never saw.
func (h *host) settingsSave(ctx context.Context, version int64, doc settings.Document, secrets map[string]string) (object, error) {
	store := h.store()
	if store == nil {
		return nil, errSettings
	}
	snap, err := store.Save(version, doc, secrets)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrConflict), errors.Is(err, settings.ErrEnvironment), errors.Is(err, core.ErrInvalid), errors.Is(err, core.ErrDenied):
			return nil, err
		}
		return nil, errSettings
	}
	h.publish(stateChange{kind: "settings.changed"})
	return h.settingsState(ctx, snap)
}

// Only the host opens an authorization page. An untrusted window cannot
// supply a URL, access token, issuer or authorization code.
func (h *host) settingsAccount(ctx context.Context, q request) (object, error) {
	if h.demo {
		return nil, core.ErrDenied
	}
	store := h.store()
	if store == nil {
		return nil, errSettings
	}
	if q.Secret != nil || q.Secrets != nil || q.URL != "" || q.Protocol != "" || q.Token != "" || q.Preset == "" || q.ProviderID == "" {
		return nil, core.ErrInvalid
	}
	var snap settings.Snapshot
	var err error
	var notice string
	if q.Op == "settingsSignIn" {
		snap, err = store.SignIn(ctx, q.Version, q.Preset, q.ProviderID)
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errLoginTimeout
		}
		if err != nil && snap.Version > q.Version {
			// Registration succeeded but authorization did not. Publish the
			// new version so the next attempt can reuse the registered client.
			_, notice = reason(err)
			err = nil
		}
	} else {
		var revoked bool
		snap, revoked, err = store.SignOut(ctx, q.Version, q.Preset, q.ProviderID)
		if !revoked {
			notice = "已在本机退出，远程撤销未确认。请在提供商的账号设置中断开此应用。"
		}
	}
	if err != nil {
		return nil, err
	}
	h.publish(stateChange{kind: "settings.changed"})
	out, err := h.settingsState(ctx, snap)
	if err == nil && notice != "" {
		out["notice"] = notice
	}
	return out, err
}

var errLoginTimeout = errors.New("登录等待超时，请重新登录")

const (
	proxyFailureMessage = "无法连接代理，请检查系统代理设置并确认代理服务已启动"
	loginNetworkMessage = "无法连接授权服务，请检查网络连接后重试"
)

// Model hints are resolved locally against the public index. This action
// cannot supply a credential or make a request to a provider URL.
func (h *host) settingsModelHints(ctx context.Context, q request) (object, error) {
	store := h.store()
	if store == nil {
		return nil, errSettings
	}
	if q.Secret != nil || q.Secrets != nil {
		return nil, core.ErrInvalid
	}
	detail, err := store.ModelHints(ctx, q.ProviderID, q.Protocol, q.URL, q.Preset, q.Name)
	if err != nil {
		return nil, err
	}
	return object{"detail": detail}, nil
}

// settingsDiscover lists the models one provider offers. It runs only for this
// request; nothing is stored and no credential comes back.
func (h *host) settingsDiscover(ctx context.Context, q request) (object, error) {
	if h.demo {
		return nil, core.ErrDenied
	}
	store := h.store()
	if store == nil {
		return nil, errSettings
	}
	details, err := store.DiscoverDetails(ctx, q.ProviderID, q.Protocol, q.URL, q.Preset, q.Secret)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrEndpoint), errors.Is(err, settings.ErrProtocolUnsupported),
			errors.Is(err, settings.ErrCredentialMissing), errors.Is(err, core.ErrInvalid):
			return nil, core.ErrInvalid
		case errors.Is(err, providerhttp.ErrProxy):
			return nil, providerhttp.ErrProxy
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
			errors.Is(err, settings.ErrSignIn), errors.Is(err, settings.ErrLoginUnavailable), errors.Is(err, settings.ErrLoginNetwork):
			return nil, err
		}
		return nil, errDiscover
	}
	models := make([]string, 0, len(details))
	for _, d := range details {
		models = append(models, d.ID)
	}
	return object{"models": models, "details": details}, nil
}

// errDiscover is the fixed reason a failed discovery reports: the provider
// answer, its address and the credential stay inside the host.
var errDiscover = errors.New("无法读取该提供商的模型列表，请检查地址、协议和凭据")

// reason maps an error to the status and the fixed text the window may see.
// Only known failures keep their own message; every other one is replaced, so
// no credential, path or window address can reach the browser.
func reason(err error) (int, string) {
	var rejected *app.ChildSendError
	if errors.As(err, &rejected) {
		return http.StatusConflict, agentFailure(rejected.Reason)
	}
	var diagnostic *sshProblem
	if errors.As(err, &diagnostic) {
		return diagnostic.status, diagnostic.message
	}
	if errors.Is(err, errSSHOutbound) {
		return http.StatusForbidden, "请为该 SSH 工作区授权当前模型目标"
	}
	if errors.Is(err, core.ErrOutcomeUnknown) {
		return http.StatusConflict, "操作结果待核对，请先检查原操作，勿重复发送"
	}
	err = modelError(err)
	var attachment *attachmentError
	if errors.As(err, &attachment) {
		return http.StatusBadRequest, attachment.Error()
	}
	switch {
	case errors.Is(err, app.ErrApprovalExpired):
		return http.StatusGone, "审批已超时，操作未执行"
	case errors.Is(err, core.ErrReviewRequired):
		return http.StatusConflict, "续聊需要人工确认，请回到主会话重新委派"
	case errors.Is(err, app.ErrHistoryOnly):
		return http.StatusConflict, "此会话仅供查看，请新建会话继续"
	case errors.Is(err, errApprovalModel):
		return http.StatusConflict, "审批模型不可用，请在「设置 → 对话」选择其他模型或跟随对话模型"
	case errors.Is(err, errSessionModelPolicy):
		return http.StatusForbidden, "任务运行时只能更换模型和思考等级"
	case errors.Is(err, errSessionModelConflict):
		return http.StatusConflict, "会话或当前任务已变化，请刷新后重试"
	case errors.Is(err, errSessionModelBusy):
		return http.StatusConflict, "当前步骤暂时无法更换模型，请稍后重试"
	case errors.Is(err, app.ErrModelContinuation):
		return http.StatusConflict, "当前工具调用需要原模型继续处理，请在本轮结束后更换模型"
	case errors.Is(err, app.ErrModelTools):
		return http.StatusConflict, "当前任务需要工具调用，请选择支持工具的模型"
	case errors.Is(err, app.ErrModelVision):
		return http.StatusConflict, "当前上下文包含图片，请选择支持图片的模型"
	case errors.Is(err, app.ErrModelEffort):
		return http.StatusConflict, "所选模型不支持该思考等级，请选择其他等级或恢复默认"
	case errors.Is(err, settings.ErrConflict):
		return http.StatusConflict, "设置已被其他窗口更新，请重新载入后再保存"
	case errors.Is(err, settings.ErrSignOut):
		return http.StatusConflict, "请先退出登录，再删除或更改提供商"
	case errors.Is(err, settings.ErrSignIn):
		return http.StatusUnauthorized, "请在「提供商」中重新登录并授权使用套餐"
	case errors.Is(err, settings.ErrLoginBrowser):
		return http.StatusServiceUnavailable, "无法打开系统浏览器，请检查默认浏览器设置"
	case errors.Is(err, settings.ErrLoginGrant):
		return http.StatusForbidden, "授权未生效，请确认账号和套餐支持此功能后重新登录"
	case errors.Is(err, settings.ErrLoginDenied):
		return http.StatusForbidden, "未同意授权，登录已取消"
	case errors.Is(err, providerhttp.ErrProxy):
		return http.StatusBadGateway, proxyFailureMessage
	case errors.Is(err, settings.ErrLoginNetwork):
		return http.StatusBadGateway, loginNetworkMessage
	case errors.Is(err, settings.ErrLoginUnavailable):
		return http.StatusBadGateway, "无法完成身份验证，请稍后重试"
	case errors.Is(err, errLoginTimeout):
		return http.StatusRequestTimeout, errLoginTimeout.Error()
	case errors.Is(err, errTrustedDirectory):
		return http.StatusBadRequest, errTrustedDirectory.Error()
	case errors.Is(err, settings.ErrEnvironment):
		return http.StatusBadRequest, "请检查本机绝对路径、变量、可信目录及快照和并发上限"
	case errors.Is(err, local.ErrSandboxAccessDenied):
		return http.StatusForbidden, "沙箱无法访问程序或依赖，请检查工具安装目录的读取权限"
	case errors.Is(err, local.ErrShellNotFound):
		return http.StatusConflict, errMissingShell.Error()
	case errors.Is(err, local.ErrExecutableNotFound):
		return http.StatusConflict, "未找到程序，请在「设置 → 执行环境」检查工具搜索路径"
	case errors.Is(err, local.ErrCheckpointFailed):
		return http.StatusConflict, "文件快照失败，请检查文件大小、存储空间和访问权限"
	case errors.Is(err, local.ErrProcessStart):
		return http.StatusConflict, "进程启动失败，请检查程序和工作目录的访问权限"
	case errors.Is(err, settings.ErrNotConfigured):
		return http.StatusConflict, "尚未配置模型，请在「设置 → 提供商」添加对话模型"
	case errors.Is(err, settings.ErrModelNotFound), errors.Is(err, settings.ErrModelKind),
		errors.Is(err, settings.ErrModelDisabled), errors.Is(err, settings.ErrProviderDisabled),
		errors.Is(err, settings.ErrCredentialMissing), errors.Is(err, settings.ErrEndpoint),
		errors.Is(err, settings.ErrProtocolUnsupported):
		return http.StatusConflict, "当前选择的模型不可用，请在「提供商」检查模型、连接和凭据"
	case errors.Is(err, asr.ErrRecording):
		return http.StatusBadRequest, "录音格式或时长无效，请重新录音"
	case errors.Is(err, errMicPermission):
		return http.StatusForbidden, errMicPermission.Error()
	case errors.Is(err, errMicMissing):
		return http.StatusConflict, errMicMissing.Error()
	case errors.Is(err, errMicCapture):
		return http.StatusConflict, errMicCapture.Error()
	case errors.Is(err, asr.ErrAuth):
		return http.StatusUnauthorized, "识别服务鉴权失败，请检查「语音」中使用的密钥或对应提供商的密钥"
	case errors.Is(err, asr.ErrBusy):
		return http.StatusServiceUnavailable, "识别服务繁忙，请稍后重试"
	case errors.Is(err, asr.ErrService):
		return http.StatusBadGateway, "语音识别失败，请检查网络或稍后重试"
	case errors.Is(err, settings.ErrMedia):
		return http.StatusBadGateway, "语音或向量服务未返回有效结果，请检查模型和服务配置"
	case errors.Is(err, errCloneProject):
		return http.StatusConflict, "无法克隆仓库，请检查 HTTPS 地址、父目录权限和同名目录"
	case errors.Is(err, errBotStartup):
		return http.StatusServiceUnavailable, errBotStartup.Error()
	case errors.Is(err, errWindow), errors.Is(err, errSettings), errors.Is(err, errDiscover), errors.Is(err, errMissingShell), errors.Is(err, errWSLTerminal), errors.Is(err, errTerminalSandbox):
		return http.StatusConflict, err.Error()
	case errors.Is(err, core.ErrDenied):
		return http.StatusForbidden, "当前权限未开放此操作，请检查访问模式和工作区限制"
	case errors.Is(err, core.ErrInvalid):
		return http.StatusBadRequest, "请求内容无效"
	case errors.Is(err, core.ErrCursorExpired):
		return http.StatusConflict, "记录已变化，请重新加载最新内容"
	case errors.Is(err, core.ErrBusy):
		return http.StatusConflict, "目标正忙，请稍后重试"
	case errors.Is(err, core.ErrNotFound):
		return http.StatusConflict, "目标不存在或已被删除，请刷新后重试"
	}
	return http.StatusConflict, "操作失败，请检查目标连接、权限和版本后刷新"
}
