package workbench

import (
	"context"
	"regexp"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/providerhttp"
	"github.com/superquail/quailharness/internal/settings"
)

var (
	providerStatus = regexp.MustCompile(`^(?:model provider|gateway) HTTP ([1-5][0-9]{2})\b`)
	stepLimit      = regexp.MustCompile(`^core: limit: maximum model steps reached \(([0-9]{1,19})\)$`)
	argumentField  = regexp.MustCompile(`^validating root: (unexpected additional properties|required: missing properties:) \["([a-zA-Z_][a-zA-Z0-9_]{0,31})"\]$`)
)

// Validation can stop a run before a tool receipt exists. Give that proposal
// its own stable row, independent of earlier calls to the same tool.
func failedToolProposal(result app.RunResult) (object, bool) {
	detail, ok := strings.CutPrefix(result.Reason, core.ErrInvalid.Error()+": ")
	if !ok {
		return nil, false
	}
	name, validation, ok := strings.Cut(detail, " arguments: ")
	if !ok {
		return nil, false
	}
	if _, known := app.BuiltinTool(name); !known {
		return nil, false
	}
	var code, field string
	if m := argumentField.FindStringSubmatch(validation); m != nil {
		code, field = "unknown_field", m[2]
		if m[1] == "required: missing properties:" {
			code = "missing_field"
		}
	}
	return object{
		"id": "invalid-arguments:" + result.RunID, "runID": result.RunID,
		"kind": "tool", "name": name, "state": "Failed",
		"error": toolArgumentFailure(name, code, field),
	}, true
}

// Only provider notices expire after a successful follow-up. Tool failures,
// storage errors and uncertain external effects still need to be visible.
func modelFailureNotice(reason string) bool {
	switch reason {
	case providerhttp.ErrProxy.Error(), settings.ErrLoginNetwork.Error(),
		"gateway transport failed", "model provider returned a streaming error", "unexpected EOF", "EOF",
		"core: invalid: incomplete model response", "core: invalid: incomplete gateway response", "core: invalid: incomplete gateway stream",
		core.ErrReasoningIdle.Error(), context.DeadlineExceeded.Error():
		return true
	}
	return strings.HasPrefix(reason, "chatgpt: ") || strings.HasPrefix(reason, "model provider returned an error") || providerStatus.MatchString(reason) ||
		strings.HasPrefix(reason, "model transport:") || strings.HasPrefix(reason, "read tcp ")
}

// The stored reason is an error string. Translate known diagnostics and only
// expose bounded identifiers, never raw provider errors, URLs or argument values.
func runFailureReason(result app.RunResult) string {
	s := result.Reason
	switch s {
	case providerhttp.ErrProxy.Error(), "model transport: " + providerhttp.ErrProxy.Error():
		return proxyFailureMessage
	case settings.ErrLoginNetwork.Error():
		return loginNetworkMessage
	case "chatgpt: subscription_sharing_usage_limit_exceeded":
		return "ChatGPT 套餐额度已用完，请在 ChatGPT 设置中查看用量"
	case "chatgpt: subscription_sharing_user_not_eligible":
		return "当前 ChatGPT 账号或工作区不支持共享套餐额度"
	case "chatgpt: subscription_sharing_unsupported_capability", "chatgpt: subscription_sharing_route_not_supported":
		return "ChatGPT 订阅不支持这次请求的功能，请检查模型和输入"
	case "chatgpt: subscription_sharing_invalid_user", "chatgpt: chatpass_v2_scope_not_authorized", "chatgpt: chatpass_v2_invalid_authorization_context", settings.ErrSignIn.Error():
		return "订阅授权不可用，请在「提供商」重新登录并授权使用套餐"
	case "chatgpt: temporarily unavailable", settings.ErrLoginUnavailable.Error():
		return "订阅服务暂时不可用，请稍后重试"
	case "chatgpt: incomplete response":
		return "ChatGPT 订阅未返回完整回复"
	}
	// Match the entire diagnostic before generic timeout and settings checks.
	// An unknown provider suffix must never be interpreted as a local error.
	if category, ok := strings.CutPrefix(s, "model provider returned an error"); ok {
		switch category {
		case ": rate_limit":
			return "模型服务限制了请求频率，请稍后再试"
		case ": quota":
			return "模型服务额度不足，请检查账户额度"
		case ": authentication":
			return "模型服务认证失败，请检查提供商凭据"
		case ": permission":
			return "模型服务拒绝访问，请检查模型权限"
		case ": model_not_found":
			return "模型服务找不到指定模型，请检查模型名称和访问权限"
		case ": invalid_request":
			return "模型服务判定请求无效，请检查模型和请求参数"
		case ": context_length":
			return "模型服务报告输入超出上下文窗口，请压缩会话或缩短输入"
		case ": overloaded":
			return "模型服务繁忙，请稍后再试"
		case ": server_error":
			return "模型服务内部错误，请稍后再试"
		case ": timeout":
			return "模型服务处理请求超时"
		default:
			return "模型服务返回错误"
		}
	}
	if m := providerStatus.FindStringSubmatch(s); m != nil {
		switch m[1] {
		case "401", "403":
			return "模型服务拒绝访问（HTTP " + m[1] + "），请检查凭据和模型权限"
		case "429":
			return "模型服务限制了请求（HTTP 429），请检查额度或稍后重试"
		case "408", "504":
			return "超时（HTTP " + m[1] + "）"
		default:
			return "模型服务返回 HTTP " + m[1]
		}
	}
	if m := stepLimit.FindStringSubmatch(s); m != nil {
		return "已达到本轮模型调用上限（" + m[1] + " 次）"
	}
	switch {
	case s == "core: limit: estimated input exceeds context window":
		return "本地估算输入和预留输出超出上下文窗口，请检查最大输出设置或压缩会话"
	case strings.HasPrefix(s, core.ErrContextOverflow.Error()):
		return "输入超过模型的上下文窗口，请压缩会话或缩短输入"
	case strings.HasPrefix(s, core.ErrBudgetExceeded.Error()):
		return "本轮运行预算不足"
	case s == "core: limit: model output truncated":
		return "模型输出达到上限，回复被截断"
	case s == "core: limit: model response too large":
		return "模型响应超过大小限制"
	case s == "core: limit: more than 128 tool calls in one reply":
		return "模型单次回复中的工具调用超过 128 项"
	case s == "core: limit: tool arguments exceed size limit":
		return "单次工具调用的参数超过大小限制"
	case strings.HasPrefix(s, core.ErrLimit.Error()):
		return "已达到运行限制"
	case strings.Contains(s, settings.ErrCredentialMissing.Error()), s == "core: denied: unresolved credential":
		return "缺少模型服务凭据，请在「提供商」中配置"
	case strings.HasPrefix(s, "settings:"), strings.Contains(s, ": settings:"):
		return "当前模型配置不可用，请检查模型和提供商设置"
	case s == core.ErrReasoningIdle.Error():
		return "超时（QH-T02）"
	case !strings.Contains(s, context.Canceled.Error()) &&
		(strings.Contains(s, context.DeadlineExceeded.Error()) || strings.Contains(strings.ToLower(s), "timeout")):
		return "超时（QH-T01）"
	case strings.HasPrefix(s, "model transport:") && strings.Contains(s, "x509:"):
		return "模型服务的 TLS 证书验证失败"
	case strings.HasPrefix(s, "model transport:") && strings.Contains(s, "no such host"):
		return "无法解析模型服务的主机名，请检查提供商地址"
	case strings.HasPrefix(s, "model transport:"), s == "gateway transport failed":
		return "无法连接模型服务，请检查网络和提供商地址"
	case s == "unexpected EOF", s == "model provider returned a streaming error", strings.HasPrefix(s, "core: invalid: incomplete "), strings.HasPrefix(s, "read tcp "):
		return "模型响应中断，未收到完整回复"
	case s == core.ErrDenied.Error():
		return "本次操作被拒绝，未记录具体原因"
	case s == "core: denied: model response":
		return "模型响应处理被拒绝"
	case s == "core: denied: tool validation":
		return "工具调用未通过校验"
	case s == "core: denied: provider refusal":
		return "模型拒绝了本次请求"
	case strings.HasPrefix(s, "core: denied: unavailable tool"):
		return "模型请求了不可用的工具或版本"
	case s == "core: denied: incompatible signed continuation":
		return "当前模型无法继续上一次工具调用，请检查模型是否已切换"
	case strings.HasPrefix(s, core.ErrDenied.Error()):
		return "当前权限不允许执行此操作"
	case s == "core: invalid: duplicate ID or malformed tool call":
		return "模型返回的工具调用编号缺失、重复或参数格式有误"
	case strings.HasPrefix(s, "core: invalid: malformed model response"):
		return "无法解析模型响应，请检查提供商协议"
	case strings.HasPrefix(s, core.ErrInvalid.Error()) && strings.Contains(s, " arguments: "):
		return "工具调用参数无效"
	case strings.HasPrefix(s, core.ErrInvalid.Error()):
		return "请求或模型响应格式无效"
	case strings.HasPrefix(s, core.ErrUnsupported.Error()):
		return "当前模型或运行环境不支持该操作"
	case s == core.ErrSandboxUnavailable.Error():
		return "当前执行环境无法启用沙箱"
	case s == core.ErrConflict.Error():
		return "运行期间状态发生冲突，请刷新后重试"
	case s == core.ErrNotFound.Error():
		return "找不到本次运行所需的资源"
	case strings.HasPrefix(s, "history append:"):
		return "无法保存会话记录"
	default:
		return "未识别的错误，请按运行编号 " + result.RunID + " 查询本地记录"
	}
}
