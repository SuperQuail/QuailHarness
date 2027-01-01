package workbench

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/providerhttp"
	"github.com/superquail/quailharness/internal/settings"
)

func TestProviderNetworkMessages(t *testing.T) {
	for _, tc := range []struct {
		cause error
		hint  string
	}{
		{providerhttp.ErrProxy, "系统代理"},
		{settings.ErrLoginNetwork, "授权服务"},
	} {
		status, msg := reason(fmt.Errorf("private proxy address and token: %w", tc.cause))
		if status != http.StatusBadGateway || !strings.Contains(msg, tc.hint) || strings.Contains(msg, "private") || strings.Contains(msg, "账号") {
			t.Errorf("unexpected network notice: %d %q", status, msg)
		}
		input := tc.cause.Error()
		if got := runFailureReason(app.RunResult{Reason: input}); got != msg || !modelFailureNotice(input) {
			t.Errorf("unexpected run notice: %q", got)
		}
	}
	input := "model transport: " + providerhttp.ErrProxy.Error()
	if got := runFailureReason(app.RunResult{Reason: input}); !strings.Contains(got, "系统代理") {
		t.Errorf("model transport lost proxy diagnosis: %q", got)
	}
}

func TestRunFailureProviderCategories(t *testing.T) {
	const prefix = "model provider returned an error"
	for _, tc := range []struct{ category, want string }{
		{": rate_limit", "模型服务限制了请求频率，请稍后再试"},
		{": quota", "模型服务额度不足，请检查账户额度"},
		{": authentication", "模型服务认证失败，请检查提供商凭据"},
		{": permission", "模型服务拒绝访问，请检查模型权限"},
		{": model_not_found", "模型服务找不到指定模型，请检查模型名称和访问权限"},
		{": invalid_request", "模型服务判定请求无效，请检查模型和请求参数"},
		{": context_length", "模型服务报告输入超出上下文窗口，请压缩会话或缩短输入"},
		{": overloaded", "模型服务繁忙，请稍后再试"},
		{": server_error", "模型服务内部错误，请稍后再试"},
		{": timeout", "模型服务处理请求超时"},
		{"", "模型服务返回错误"},
		{": ", "模型服务返回错误"},
		{": custom_PRIVATE", "模型服务返回错误"},
		{": rate_limit: PRIVATE", "模型服务返回错误"},
		{": timeout\nPRIVATE", "模型服务返回错误"},
		{": server_error: settings: PRIVATE", "模型服务返回错误"},
		{": model provider HTTP 401", "模型服务返回错误"},
	} {
		if got := runFailureReason(app.RunResult{Reason: prefix + tc.category, RunID: "PRIVATE"}); got != tc.want {
			t.Errorf("category %q: got %q, want %q", tc.category, got, tc.want)
		}
	}
}

func TestRunFailureDeniedSources(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{"core: denied", "本次操作被拒绝，未记录具体原因"},
		{"core: denied: model response", "模型响应处理被拒绝"},
		{"core: denied: tool validation", "工具调用未通过校验"},
		{"core: denied: provider refusal", "模型拒绝了本次请求"},
		{"core: denied: unresolved credential", "缺少模型服务凭据，请在「提供商」中配置"},
		{"core: denied: unavailable tool or version", "模型请求了不可用的工具或版本"},
		{"core: denied: incompatible signed continuation", "当前模型无法继续上一次工具调用，请检查模型是否已切换"},
		{"core: denied: workspace policy", "当前权限不允许执行此操作"},
		{"core: denied: model response: PRIVATE", "当前权限不允许执行此操作"},
		{"core: denied: tool validation extra", "当前权限不允许执行此操作"},
		{"model provider HTTP 403: PRIVATE", "模型服务拒绝访问（HTTP 403），请检查凭据和模型权限"},
	} {
		for _, calls := range []int64{0, 1} {
			result := app.RunResult{Reason: tc.reason, Usage: core.Usage{Calls: calls}}
			if got := runFailureReason(result); got != tc.want {
				t.Errorf("reason %q, calls %d: got %q, want %q", tc.reason, calls, got, tc.want)
			}
		}
	}
	if got := toolFailureReason(app.Activity{Error: "denied"}); got != "工具调用未获授权" {
		t.Fatalf("tool permission denial changed: %q", got)
	}
}

func TestToolFailureInvalidCWD(t *testing.T) {
	a := app.Activity{Name: "exec_command", Error: "invalid_arguments", ErrorReason: "invalid_cwd", ErrorField: "cwd", Args: json.RawMessage(`{"cwd":"/PRIVATE"}`)}
	if got := toolFailureReason(a); got != "工作目录 cwd 无效，请使用工作区相对路径或省略" {
		t.Fatalf("invalid cwd: %q", got)
	}
	a.ErrorField = "PRIVATE"
	if got := toolFailureReason(a); got != "exec_command 的调用参数无效" {
		t.Fatalf("unexpected field: %q", got)
	}
	a.Error, a.ErrorField = "denied", "cwd"
	if got := toolFailureReason(a); got != "工具调用未获授权" {
		t.Fatalf("permission denial: %q", got)
	}
}

func TestMessagesProviderErrorSanitized(t *testing.T) {
	const want = "模型服务额度不足，请检查账户额度"
	const frame = `{"error":{"code":"insufficient_quota","type":"invalid_request_error","message":"PRIVATE_BODY","param":"PRIVATE_ARG","request_id":"PRIVATE_ID"}}`
	var calls atomic.Int32
	client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		body := frame
		if req.Header.Get("Accept") == "text/event-stream" {
			body = "data: " + frame + "\n\n"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	m, err := core.NewModel(core.ModelConfig{Protocol: "openai", RemoteID: "demo", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	e, err := app.New(m)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx := t.Context()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.Chat(ctx, "hello")
	if err != nil || result.State != "Failed" || calls.Load() != 1 {
		t.Fatalf("state=%s, calls=%d, err=%v", result.State, calls.Load(), err)
	}
	v, err := messages(ctx, e, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows := v["messages"].([]object)
	if result.Reason != "model provider returned an error: quota" || v["failureReason"] != want || len(rows) != 2 || rows[1]["role"] != "failure" || rows[1]["text"] != want {
		t.Fatalf("reason=%q, notice=%v, rows=%d", result.Reason, v["failureReason"], len(rows))
	}
	data, err := json.Marshal(v)
	if err != nil || strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "insufficient_quota") {
		t.Fatal("provider error escaped into the workbench")
	}
}
