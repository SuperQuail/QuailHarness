package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestMessagesHideProviderFailureOnlyAfterASuccessfulFollowUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	cfg := app.Config{DataDir: t.TempDir(), Model: core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if req.Messages[len(req.Messages)-1].Text == "first" {
			return core.Reply{}, errors.New("model provider HTTP 429: private")
		}
		close(started)
		select {
		case <-release:
			return core.Reply{Text: "done"}, nil
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		}
	})}
	open := func() *app.Engine {
		t.Helper()
		e, err := app.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	failed, err := s.Chat(ctx, "first")
	if err != nil || failed.State != "Failed" {
		t.Fatal(failed.State, err)
	}
	checkFailure := func() {
		t.Helper()
		v, err := messages(ctx, e, s.ID)
		reason, _ := v["failureReason"].(string)
		if err != nil || v["runID"] != failed.RunID || v["state"] != "Failed" ||
			!strings.Contains(reason, "HTTP 429") || strings.Contains(reason, "private") || v["error"] != nil {
			t.Fatalf("missing or unsafe failure detail: %v, %v", v, err)
		}
	}
	checkFailure()
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	defer e.Close()
	checkFailure()
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.Send(ctx, "retry")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	v, err := messages(ctx, e, s.ID)
	if err != nil || v["runID"] != next.ID || v["failureReason"] != nil {
		t.Fatal(v, err)
	}
	lines := v["messages"].([]object)
	if len(lines) != 3 || lines[0]["text"] != "first" || lines[1]["role"] != "failure" || lines[1]["runID"] != failed.RunID ||
		!strings.Contains(lines[1]["text"].(string), "HTTP 429") || strings.Contains(lines[1]["text"].(string), "private") || lines[2]["text"] != "retry" {
		t.Fatalf("notice lost before a successful response: %v", lines)
	}
	close(release)
	done, err := e.Runs().Wait(ctx, next.ID)
	if err != nil || done.State != "Succeeded" {
		t.Fatal(done.State, err)
	}
	v, err = messages(ctx, e, s.ID)
	if err != nil || v["runID"] != done.RunID || v["failureReason"] != nil {
		t.Fatalf("stale failure: %v, %v", v, err)
	}
	lines = v["messages"].([]object)
	if len(lines) != 3 || lines[0]["text"] != "first" || lines[0]["runID"] != failed.RunID ||
		lines[1]["text"] != "retry" || lines[2]["text"] != "done" || lines[2]["runID"] != done.RunID {
		t.Fatalf("only the provider notice should disappear: %v", lines)
	}
	if record, err := e.Runs().Result(ctx, failed.RunID); err != nil || record.State != "Failed" || record.Reason != failed.Reason {
		t.Fatal("hiding a notice changed the run record", record, err)
	}
}

func TestMessagesHideOldProviderFailureWhileFollowUpToolRuns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	tools := core.NewToolRegistry()
	tool := core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Look up a value.", Schema: json.RawMessage(`{"type":"object"}`)}
	if err := tools.Register(tool, func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		close(started)
		select {
		case <-release:
			return json.RawMessage(`"ok"`), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}); err != nil {
		t.Fatal(err)
	}
	e, err := app.Open(ctx, app.Config{DataDir: t.TempDir(), Tools: tools, Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		switch {
		case last.Text == "first":
			return core.Reply{}, errors.New("model provider returned an error: authentication")
		case last.Role == "tool":
			return core.Reply{}, errors.New("model provider returned an error: quota")
		default:
			return core.Reply{Calls: []core.ProposedCall{{Tool: tool.Ref, CallID: "check", Args: json.RawMessage(`{}`)}}}, nil
		}
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if first, err := s.Chat(ctx, "first"); err != nil || first.State != "Failed" {
		t.Fatal(first, err)
	}
	next, err := s.Send(ctx, "继续")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	v, err := messages(ctx, e, s.ID)
	if err != nil || v["state"] != "Running" || len(v["messages"].([]object)) != 2 || v["failureReason"] != nil {
		t.Fatal("successful tool proposal should dismiss the old error", v, err)
	}
	close(release)
	if result, err := e.Runs().Wait(ctx, next.ID); err != nil || result.State != "Failed" {
		t.Fatal(result, err)
	}
	v, err = messages(ctx, e, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	lines := v["messages"].([]object)
	if len(lines) != 3 || lines[2]["runID"] != next.ID || lines[2]["role"] != "failure" || !strings.Contains(lines[2]["text"].(string), "额度不足") {
		t.Fatal("only the new failure should be shown", lines)
	}
}

func TestMessagesKeepInterruptedToolTurnOnContinue(t *testing.T) {
	t.Run("succeeded", func(t *testing.T) { checkInterruptedTurn(t, false) })
	t.Run("stopped-then-deleted", func(t *testing.T) { checkInterruptedTurn(t, true) })
}

func checkInterruptedTurn(t *testing.T, stop bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var calls atomic.Int32
	continued := make(chan struct{})
	cfg := app.Config{DataDir: t.TempDir(), Root: t.TempDir(), Mode: core.FullAccess, Toolset: toolset.Of(toolset.Commands),
		Runner: core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
			calls.Add(1)
			return nil, errors.Join(core.ErrOutcomeUnknown, errors.New("private transport error"))
		}),
		Model: core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
			last := req.Messages[len(req.Messages)-1]
			if last.Text == "核验进度" {
				return core.Reply{Text: "检查文件", Calls: []core.ProposedCall{{
					Tool: core.ToolRef{Name: "exec_command"}, CallID: "check", Args: json.RawMessage(`{"argv":["go","version"]}`),
				}}}, nil
			}
			data, _ := json.Marshal(req.Messages)
			history := string(data)
			if last.Text != "继续" || strings.Count(history, "核验进度") != 1 || strings.Contains(history, "private") ||
				strings.Count(history, "exec_command") != 1 || !strings.Contains(history, "exec_command=Unknown") ||
				!strings.Contains(history, "Do not repeat actions.") || strings.Contains(history, "argv") || strings.Contains(history, "检查文件") {
				t.Error("missing earlier user input, misleading outcome or unsafe replay")
			}
			if stop {
				close(continued)
				<-ctx.Done()
				return core.Reply{}, ctx.Err()
			}
			return core.Reply{Text: "已核对"}, nil
		}),
	}
	e, err := app.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	// The host delete ticket below targets the local workspace.
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "local"})
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := s.Chat(ctx, "核验进度")
	if err != nil || interrupted.State != "Unknown" {
		t.Fatal(interrupted, err)
	}
	next, err := s.Send(ctx, "继续")
	if err != nil {
		t.Fatal(err)
	}
	wantState, wantLines := "Succeeded", 4
	if stop {
		select {
		case <-continued:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if _, err = e.Runs().Cancel(ctx, next.ID, "", app.Expect(next.Version)); err != nil {
			t.Fatal(err)
		}
		wantState, wantLines = "Cancelled", 3
	}
	if _, err := e.Runs().Wait(ctx, next.ID); err != nil {
		t.Fatal(err)
	}
	view, err := messages(ctx, e, s.ID)
	if err != nil || view["runID"] != next.ID || view["state"] != wantState || view["failureReason"] != nil {
		t.Fatal("wrong current run", view, err)
	}
	lines := view["messages"].([]object)
	if len(lines) != wantLines || lines[0]["text"] != "核验进度" || lines[1]["role"] != "failure" || lines[1]["runID"] != interrupted.RunID ||
		!strings.Contains(lines[1]["text"].(string), "结果未知") || lines[2]["text"] != "继续" || !stop && lines[3]["text"] != "已核对" {
		t.Fatalf("lost the interrupted turn: %v", lines)
	}
	data, err := json.Marshal(view)
	if err != nil || strings.Contains(string(data), "private") || !strings.Contains(string(data), "检查文件") ||
		!strings.Contains(string(data), "exec_command") || calls.Load() != 1 {
		t.Fatalf("unsafe, missing or repeated tool activity: %s, calls=%d, err=%v", data, calls.Load(), err)
	}
	if stop {
		h := &host{mode: core.FullAccess}
		ctx = context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{"local": e})
		targets := []target{{"local", s.ID}}
		p, err := h.preview(ctx, targets)
		if err != nil {
			t.Fatal(err)
		}
		item := p["items"].([]object)[0]
		if item["running"] != false || item["canStop"] != false || item["canDiscard"] != true {
			t.Fatal("stopped session blocked by previous unknown result", item)
		}
		res, err := h.confirm(ctx, request{Token: p["token"].(string), Targets: targets, Decision: "delete_selected"})
		if err != nil || res["deleted"] != 1 || res["skipped"] != 0 || calls.Load() != 1 {
			t.Fatal("direct deletion failed or replayed earlier work", res, err)
		}
	}
}

func TestRunFailureReason(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"core: limit: maximum model steps reached (32)", "32 次"},
		{"core: limit: estimated input exceeds context window", "预留输出超出上下文窗口，请检查最大输出设置"},
		{"core: limit: more than 128 tool calls in one reply", "128 项"},
		{"core: limit: tool arguments exceed size limit", "参数超过"},
		{"core: context overflow: model provider HTTP 400", "上下文窗口"},
		{"core: budget exceeded", "预算"},
		{"gateway HTTP 503", "HTTP 503"},
		{"model transport: dial tcp private: i/o timeout", "超时"},
		{"model transport: tls: failed to verify certificate: x509: private", "证书"},
		{"model transport: dial tcp: lookup private: no such host", "主机名"},
		{"model transport: https://private/?token=private", "无法连接"},
		{"core: invalid: duplicate ID or malformed tool call", "工具调用编号"},
		{"core: invalid: malformed model response: private", "无法解析模型响应"},
		{"provider's raw private response", "run-id"},
	} {
		got := runFailureReason(app.RunResult{Reason: tc.input, RunID: "run-id"})
		if !strings.Contains(got, tc.want) || strings.Contains(got, "private") {
			t.Errorf("input %q: got %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestRunFailureReasonTimeouts(t *testing.T) {
	const (
		qhT01 = "超时（QH-T01）"
		qhT02 = "超时（QH-T02）"
	)
	for _, tc := range []struct{ name, input, want string }{
		{"reasoning idle sentinel", core.ErrReasoningIdle.Error(), qhT02},
		{"deadline exceeded", context.DeadlineExceeded.Error(), qhT01},
		{"wrapped deadline exceeded", `model transport: Post "https://private/v1": context deadline exceeded`, qhT01},
		{"client timeout awaiting headers", "context deadline exceeded (Client.Timeout exceeded while awaiting headers)", qhT01},
		{"client timeout reading body", "net/http: request canceled (Client.Timeout or context cancellation while reading body)", qhT01},
		{"wrapped client timeout reading body", "model transport: net/http: request canceled (Client.Timeout or context cancellation while reading body)", qhT01},
		{"dial io timeout", "model transport: dial tcp private: i/o timeout", qhT01},
		{"http 408", "model provider HTTP 408", "超时（HTTP 408）"},
		{"http 408 with private detail", "gateway HTTP 408: private", "超时（HTTP 408）"},
		{"http 504", "model provider HTTP 504", "超时（HTTP 504）"},
		{"http 504 with private detail", "gateway HTTP 504: private", "超时（HTTP 504）"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runFailureReason(app.RunResult{Reason: tc.input, RunID: "run-id-private"})
			if got != tc.want {
				t.Fatalf("runFailureReason(%q) = %q, want exact %q", tc.input, got, tc.want)
			}
			for _, extra := range []string{"run-id-private", "private", "运行编号", "重试", "查询"} {
				if strings.Contains(got, extra) {
					t.Fatalf("reason %q leaked extra detail %q", got, extra)
				}
			}
		})
	}

	for _, input := range []string{
		core.ErrReasoningIdle.Error() + ": private detail",
		"wrapped: " + core.ErrReasoningIdle.Error(),
	} {
		if got := runFailureReason(app.RunResult{Reason: input, RunID: "run-id"}); got == qhT02 {
			t.Errorf("non-exact reasoning idle reason %q matched QH-T02", input)
		}
	}

	for _, input := range []string{
		context.Canceled.Error(),
		`model transport: Post "https://private/v1": context canceled`,
		"net/http: request canceled",
	} {
		got := runFailureReason(app.RunResult{Reason: input, RunID: "run-id"})
		if strings.Contains(got, "超时") || strings.Contains(got, "QH-T") || strings.Contains(got, "private") {
			t.Errorf("manual cancellation %q classified as timeout: %q", input, got)
		}
	}

	for _, tc := range []struct{ input, want string }{
		{"model provider HTTP 429: private", "模型服务限制了请求（HTTP 429），请检查额度或稍后重试"},
		{"gateway HTTP 503", "模型服务返回 HTTP 503"},
		{"core: budget exceeded", "本轮运行预算不足"},
		{"model transport: tls: failed to verify certificate: x509: private", "模型服务的 TLS 证书验证失败"},
	} {
		if got := runFailureReason(app.RunResult{Reason: tc.input, RunID: "run-id"}); got != tc.want {
			t.Errorf("non-timeout classification %q = %q, want exact %q", tc.input, got, tc.want)
		}
	}
}

func TestMessagesTimeoutFailureHasOnlyCodeAndLabel(t *testing.T) {
	for _, tc := range []struct{ name, reason, want string }{
		{"reasoning idle", core.ErrReasoningIdle.Error(), "超时（QH-T02）"},
		{"client timeout", "model transport: net/http: request canceled (Client.Timeout or context cancellation while reading body)", "超时（QH-T01）"},
		{"http 504", "model provider HTTP 504", "超时（HTTP 504）"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			model := core.ModelFunc(func(_ context.Context, _ core.Request) (core.Reply, error) {
				return core.Reply{}, errors.New(tc.reason)
			})
			e, err := app.Open(ctx, app.Config{DataDir: t.TempDir(), Model: model})
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			s, err := e.Sessions().Create(ctx, app.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			failed, err := s.Chat(ctx, "hello")
			if err != nil || failed.State != "Failed" {
				t.Fatal(failed.State, err)
			}
			v, err := messages(ctx, e, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if v["failureReason"] != tc.want {
				t.Fatalf("failureReason = %v, want exact %q", v["failureReason"], tc.want)
			}
			rows := v["messages"].([]object)
			found := false
			for _, row := range rows {
				if row["role"] == "failure" {
					found = true
					if row["text"] != tc.want {
						t.Fatalf("failure line text = %v, want exact %q", row["text"], tc.want)
					}
				}
			}
			if !found {
				t.Fatal("missing failure row", rows)
			}
		})
	}
}

func TestMessagesToolErrorsStayWithTheirOwnSteps(t *testing.T) {
	for _, tc := range []struct{ name, state, field string }{{"terminal", "Failed", "path"}, {"corrected", "Succeeded", "root"}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				call := core.ProposedCall{Tool: core.ToolRef{Name: "grep"}, CallID: "valid", Args: json.RawMessage(`{"pattern":"onPaste"}`)}
				switch len(req.Messages) {
				case 1:
					return core.Reply{Calls: []core.ProposedCall{call}}, nil
				case 3:
					if tc.state == "Failed" {
						// Replay the terminal diagnostic recorded before a receipt existed.
						return core.Reply{}, errors.New(`core: invalid: grep arguments: validating root: unexpected additional properties ["path"]`)
					}
					call.CallID, call.Args = "bad", json.RawMessage(`{"pattern":"onPaste","root":"src"}`)
					return core.Reply{Calls: []core.ProposedCall{call}}, nil
				case 5:
					call.CallID, call.Args = "fixed", json.RawMessage(`{"pattern":"onPaste","path":"."}`)
					return core.Reply{Calls: []core.ProposedCall{call}}, nil
				}
				return core.Reply{Text: "done"}, nil
			})
			e, err := app.Open(ctx, app.Config{Model: model, Toolset: toolset.Only("grep"), Root: t.TempDir(), DataDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			s, err := e.Sessions().Create(ctx, app.SessionConfig{})
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.Chat(ctx, "find")
			if err != nil || r.State != tc.state {
				t.Fatal(r, err)
			}
			var id any
			for range 2 {
				v, err := messages(ctx, e, s.ID)
				if err != nil || v["failureReason"] != nil {
					t.Fatal("tool error escaped into run status", v, err)
				}
				rows := v["activity"].([]object)
				if len(rows) < 2 || rows[0]["name"] != "grep" || rows[0]["state"] != "Succeeded" || rows[0]["error"] != nil {
					t.Fatal("earlier grep lost or mislabelled", rows)
				}
				bad := rows[1]
				if bad["kind"] != "tool" || bad["runID"] != r.RunID || bad["name"] != "grep" || bad["state"] != "Failed" ||
					bad["args"] != nil || bad["result"] != nil ||
					bad["error"] != "grep 不支持参数 "+tc.field || bad["id"] == nil || bad["id"] == "" || bad["id"] == rows[0]["id"] || id != nil && id != bad["id"] {
					t.Fatal("invalid tool diagnostic", bad)
				}
				id = bad["id"]
				if tc.state == "Failed" && len(rows) != 2 || tc.state == "Succeeded" &&
					(len(rows) != 3 || rows[2]["state"] != "Succeeded" || rows[2]["error"] != nil || rows[2]["id"] == id) {
					t.Fatal("wrong activity sequence", rows)
				}
			}
		})
	}
}

func TestToolFailureReason(t *testing.T) {
	for _, tc := range []struct{ code, reason, field, want string }{
		{app.ReviewFailedCode, "timeout", "", "自动审批超时"},
		{app.ReviewFailedCode, "instruction_changed", "", "用户指令已更新"},
		{app.ReviewFailedCode, "policy_changed", "", "权限已变化"},
		{app.ReviewFailedCode, "target_changed", "", "操作目标已变化"},
		{app.ReviewDeniedCode, "", "", "自动审批已拒绝"},
		{app.ReviewFailedCode, "private", "", "自动审批失败"},
		{"timeout", "", "", "工具执行超时"},
		{"limit", "", "", "搜索超出工具限制"},
		{"operation_failed", "private", "", "工具执行失败"},
		{"invalid_arguments", "missing_field", "pattern", "缺少必填参数 pattern"},
		{"invalid_arguments", "invalid_value", "context", "参数 context 取值无效"},
		{"invalid_arguments", "duplicate_keys", "", "重复字段"},
		{"invalid_arguments", "unknown_field", "", "不支持的参数"},
	} {
		got := toolFailureReason(app.Activity{Name: "grep", Error: tc.code, ErrorReason: tc.reason, ErrorField: tc.field})
		if !strings.Contains(got, tc.want) || strings.Contains(got, "private") {
			t.Errorf("%q: got %q, want %q", tc.code, got, tc.want)
		}
	}
	row, ok := failedToolProposal(app.RunResult{Reason: `core: invalid: grep arguments: validating root: got "private"`})
	if !ok || row["error"] != "grep 的调用参数无效" {
		t.Fatal("raw validator text exposed", row)
	}
}
