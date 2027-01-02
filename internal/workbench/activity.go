package workbench

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

const reasoningInlineLimit = 16 << 10

// A direct session is scoped to its workspace. A dispatched one uses the
// project scope and must still be visible through the current Bot binding.
// Reading is allowed before and after takeover, without granting control.
func (h *host) activitySession(ctx context.Context, e *app.Engine, q request) (*app.Session, error) {
	if q.WorkspaceID == "" || q.SessionID == "" {
		return nil, core.ErrInvalid
	}
	s, err := e.Sessions().Get(ctx, q.SessionID)
	if err != nil {
		return nil, err
	}
	if s.ID != q.SessionID {
		return nil, core.ErrDenied
	}
	if s.Scope != q.WorkspaceID {
		if err := h.checkDispatch(ctx, q.WorkspaceID, s.SessionInfo, app.Run{}); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Check the exact visible binding without refreshing unrelated Bot runs.
// A takeover can legitimately start a later run in the same session.
func (h *host) checkDispatch(ctx context.Context, workspaceID string, s app.SessionInfo, run app.Run) error {
	a := sessionAccess{h: h}
	a.load(ctx)
	if a.err != nil {
		return a.err
	}
	item := a.bindings[target{workspaceID, s.ID}]
	if item.RunID == "" || item.ProjectID != s.Scope || item.State == "Unavailable" || item.RunID == run.ID && item.TaskID != run.TaskID {
		return core.ErrDenied
	}
	return nil
}

func (h *host) reasoningDetail(ctx context.Context, e *app.Engine, q request) (object, error) {
	if q.RunID == "" || q.TurnID == "" {
		return nil, core.ErrInvalid
	}
	s, err := h.activitySession(ctx, e, q)
	if err != nil {
		return nil, err
	}
	// SessionActivity filters by owning session and only projects reasoning
	// from the root task. Never look up raw events or provider continuations.
	rows, err := s.SessionActivity(ctx, []string{q.RunID})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Kind == "summary" && row.RunID == q.RunID && row.TurnID == q.TurnID {
			return object{"text": row.Summary, "reasoningKind": row.ReasoningKind}, nil
		}
	}
	return nil, core.ErrNotFound
}

// Preserve first occurrence across all roles. The input may be on another
// page. Only the newest page supplies an additional, still-active run.
func activityRunIDs(ms []core.Message, active string) []string {
	seen := make(map[string]bool, len(ms))
	ids := make([]string, 0, len(ms)+1)
	for _, m := range ms {
		if id := m.RunID; id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if active != "" && !seen[active] {
		ids = append(ids, active)
	}
	return ids
}

func transcriptActivity(ctx context.Context, s *app.Session, ms []core.Message, active string) ([]object, error) {
	ids := activityRunIDs(ms, active)
	if len(ids) == 0 {
		return []object{}, nil
	}
	events, err := s.SessionActivity(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]object, len(events))
	// Prefer recent details. Never send full image data or unbounded logs.
	budget := 2 << 20
	for i := len(events) - 1; i >= 0; i-- {
		a := events[i]
		row := object{"id": a.ID, "seq": a.Seq, "runID": a.RunID, "kind": a.Kind, "name": a.Name, "state": a.State, "taskID": a.TaskID}
		if agent := a.Agent; agent != nil {
			row["agent"] = object{"parentID": agent.ParentID, "version": agent.Version,
				"canContinue": agent.CanContinue, "sessionVersion": agent.SessionVersion,
				"messages": agentLines(agent.Messages), "lastSeq": agent.LastSeq,
				"started": agent.Started, "calls": agent.Calls, "note": clipText(agent.Note, 2048)}
		}
		if a.Truncated {
			row["truncated"] = true
		}
		if a.TurnID != "" {
			row["turnID"] = a.TurnID
		}
		if a.Error != "" {
			row["error"] = toolFailureReason(a)
		}
		if a.ExitCode != nil {
			row["exitCode"] = *a.ExitCode
		}
		if a.JobID != "" {
			row["jobID"] = a.JobID
		}
		if a.ParallelGroup != "" {
			row["parallelGroup"] = a.ParallelGroup
		}
		if a.UntrackedService {
			row["untrackedService"] = true
		}
		if a.CheckpointSkipped > 0 {
			row["checkpoint_skipped"] = a.CheckpointSkipped
		}
		if a.CheckpointFailed {
			row["checkpoint_error"] = "checkpoint_failed"
		}
		if a.CheckpointDisabled {
			row["checkpoint_disabled"] = true
		}
		if a.SandboxHint {
			row["sandbox_hint"] = true
		}
		if a.Summary != "" {
			if a.Kind == "summary" {
				row["summary"] = a.Summary
				row["reasoningKind"] = a.ReasoningKind
				if len(a.Summary) > reasoningInlineLimit {
					row["summary"] = clipText(a.Summary, 1024)
					row["summaryTruncated"] = true
				}
			} else {
				row["summary"] = clipText(a.Summary, 16384)
			}
		}
		for _, part := range []struct {
			name string
			raw  json.RawMessage
		}{{"args", a.Args}, {"result", a.Result}} {
			if len(part.raw) == 0 {
				continue
			}
			if budget <= 0 {
				row["truncated"] = true
				continue
			}
			// Preserve literal tool keys, including file names in baselines.
			var value any
			d := json.NewDecoder(strings.NewReader(string(part.raw)))
			d.UseNumber()
			if err := d.Decode(&value); err != nil {
				continue
			}
			redactActivity(value)
			b, err := json.Marshal(value)
			if err != nil {
				continue
			}
			limit := min(16384, budget)
			if len(b) > limit {
				row["truncated"] = true
				if command, ok := value.(map[string]any); ok && part.name == "result" && (a.Name == "exec_command" || a.Name == "job_output") {
					row[part.name] = commandExcerpt(command, limit)
				} else {
					row[part.name] = clipText(string(b), limit)
				}
			} else {
				row[part.name] = value
			}
			budget -= min(len(b), limit)
		}
		out[i] = row
	}
	return out, nil
}

// Keep the structure of a long command result. A prefix of serialized
// JSON can omit stderr entirely, especially with duplicated stdout.
func commandExcerpt(command map[string]any, limit int) object {
	out := object{"truncated": true}
	for _, key := range []string{"state", "exit_code", "timed_out", "exit_reason", "output_ref", "stderr", "output", "stdout"} {
		v, ok := command[key]
		if !ok || key == "stdout" && out["output"] != nil {
			continue
		}
		text, isText := v.(string)
		if isText && text == "" {
			continue
		}
		out[key] = v
		for {
			b, err := json.Marshal(out)
			if err == nil && len(b) <= limit {
				break
			}
			if !isText || len(text) < 16 || (key != "stderr" && key != "output" && key != "stdout") {
				delete(out, key)
				break
			}
			n := min(len(text)/4, limit/2)
			end := len(text) - n
			for end < len(text) && !utf8.RuneStart(text[end]) {
				end++
			}
			text = clipText(text, n) + text[end:]
			out[key] = text
		}
	}
	return out
}

func toolArgumentFailure(name, code, field string) string {
	switch code {
	case "invalid_cwd":
		if name == "exec_command" && field == "cwd" {
			return "工作目录 cwd 无效，请使用工作区相对路径或省略"
		}
	case "unknown_field":
		if field == "" {
			return name + " 收到了不支持的参数"
		}
		return name + " 不支持参数 " + field
	case "missing_field":
		return strings.TrimSpace(name + " 缺少必填参数 " + field)
	case "invalid_value":
		if field != "" {
			return name + " 的参数 " + field + " 取值无效"
		}
	case "duplicate_keys":
		return name + " 的参数包含重复字段"
	}
	return name + " 的调用参数无效"
}

// Match the public App reason codes, never render a stored host error.
var toolReasonText = map[string]string{
	"destination_exists":     "目标已存在，请选择其他位置",
	"read_required":          "请先读取当前文件",
	"file_changed":           "文件已经变化，请重新读取后再修改",
	"invalid_text":           "文件内容不是有效的 UTF-8 文本或包含空字符",
	"invalid_edit":           "编辑内容为空或无效",
	"invalid_pattern":        "搜索表达式无效",
	"not_directory":          "指定路径不是目录",
	"invalid_cursor":         "读取位置与路径或范围不匹配",
	"text_not_found":         "找不到待替换的原文，请核对当前文件",
	"patch_context_mismatch": "补丁上下文与当前文件不匹配",
	"ambiguous_edit":         "匹配到多个位置，请补充上下文",
	"invalid_patch":          "补丁格式或目标无效",
	"batch_dependency":       "同批修改相互依赖，请分步提交",
	"child_capacity":         "本轮子 Agent 总数已达上限，请使用已有子 Agent 或由主任务继续",
	"child_concurrency":      "子 Agent 并发数已达上限，请等待其他子任务完成",
	"parallel_workspace":     "并行写入需要独立工作区，请等待其他子任务完成或改用只读子任务",
	"review_escalation":      "自动审批不能授予沙箱外权限，请在授权范围内执行",
	"outside_workspace":      "目标路径超出工作区授权范围",
	"external_read":          "未获准读取工作区外的文件",
	"read_only":              "当前任务只允许读取",
	"approval_denied":        "用户已拒绝本次操作",
	"tool_unavailable":       "当前任务无法使用该工具",
	"tool_not_loaded":        "当前任务尚未加载该工具",
	"job_tools_required":     "后台或交互式命令需要作业管理工具",
	"command_target":         "命令或作业目标不可用，请检查目标和归属",
	"commands_disabled":      "当前权限不允许执行命令",
	"sandbox_policy":         "命令超出当前沙箱允许的范围",
	"sandbox_mode":           "只有工作区读写模式可申请沙箱外权限",
	"sandbox_foreground":     "仅非交互式前台命令可申请沙箱外权限",
	"sandbox_unavailable":    "工作区沙箱不可用",
	"not_direct_child":       "只能操作当前任务的直接子 Agent",
	"policy_denied":          "当前权限策略不允许此操作",
	"access_denied":          "操作系统拒绝访问，请检查文件和目录权限",
	"missing_path":           "所需文件或目录不存在",
	"invalid_argument":       "操作系统不接受当前参数",
	"closed":                 "所需资源已关闭",
}

func toolFailureReason(a app.Activity) string {
	if message := toolReasonText[a.ErrorReason]; message != "" && a.Error != app.ReviewFailedCode && a.Error != "invalid_arguments" {
		if a.Error == "process_start_failed" {
			return "进程启动失败，" + message
		}
		if a.Error == "checkpoint_failed" {
			return "执行前快照失败，" + message
		}
		return message
	}
	if strings.HasPrefix(a.Name, "agent_") {
		switch a.Error {
		case "model_disabled", "model_missing", "model_auth", "model_rate_limit", "model_connection", "context_exceeded", "budget_exceeded", "step_limit", "child_terminal", "child_not_running", "parent_stopped", "user_stopped":
			return agentFailure(a.Error)
		}
	}
	switch a.Error {
	case "invalid_arguments":
		return toolArgumentFailure(a.Name, a.ErrorReason, a.ErrorField)
	case app.ReviewFailedCode:
		switch a.ErrorReason {
		case "timeout":
			return "自动审批超时，工具未执行"
		case "invalid_output":
			return "自动审批结果无效，工具未执行"
		case "unavailable":
			return "自动审批服务不可用，工具未执行"
		case "cancelled":
			return "自动审批已取消，工具未执行"
		case "instruction_changed":
			return "用户指令已更新，工具未执行"
		case "policy_changed", "task_authorization_changed":
			return "权限已变化，工具未执行"
		case "approval_model_changed":
			return "审批模型已切换，工具未执行"
		case "target_changed", "workspace_changed":
			return "操作目标已变化，请重新读取后再试"
		case "inactive":
			return "任务已结束，工具未执行"
		case "stale", "review_missing", "call_changed", "tool_changed", "arguments_changed":
			return "自动审批结果已失效，工具未执行"
		case "input_budget":
			return "自动审批内容超过输入限制，工具未执行"
		}
		return "自动审批失败，工具未执行"
	case app.ReviewDeniedCode:
		return "自动审批已拒绝，工具未执行"
	case "denied":
		return "工具调用未获授权"
	case "limit":
		if a.Name == "grep" {
			return "搜索超出工具限制，请缩小搜索范围"
		}
		return "已达到工具执行限制"
	case "timeout":
		return "工具执行超时"
	case "conflict":
		return "目标已发生变化，请重新读取后再试"
	case "queue_timeout":
		return "等待执行超时，命令未启动"
	case "checkpoint_timeout":
		return "执行前快照超时，命令未启动。请检查工作区大小和快照耗时"
	case "command_timeout":
		return "命令执行超时"
	case "command_stopped":
		return "命令已停止"
	case "command_failed":
		return "命令执行失败"
	case "approval_timeout":
		return "审批已超时，操作未执行"
	case "not_found":
		return "找不到操作目标"
	case "executable_not_found":
		return "未找到程序，请在「设置 → 执行环境」检查工具搜索路径"
	case "shell_not_found":
		return errMissingShell.Error()
	case "checkpoint_failed":
		return "未能创建执行前快照，请检查存储空间和文件访问权限"
	case "sandbox_access_denied":
		return "沙箱无法访问程序或依赖，请检查工具安装目录的读取权限"
	case "process_start_failed":
		return "进程启动失败，请检查程序和工作目录的访问权限"
	case "invalid":
		return "工具请求无效"
	case "sandbox_unavailable":
		return "工具执行环境无法启用沙箱"
	case "budget_exceeded":
		return "工具执行预算不足"
	case "busy":
		return "操作目标正忙"
	case "unsupported":
		return "当前环境不支持此操作"
	case "cancelled":
		return "工具调用已取消"
	case "unknown", "lost_receipt":
		return "无法确认执行结果，请先检查操作是否生效"
	case "operation_failed":
		if a.Name == "exec_command" {
			return "命令执行失败，未返回错误详情"
		}
	}
	return "工具执行失败"
}

func clipText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return strings.TrimSpace(s[:limit]) + "…"
}

func redactActivity(value any) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			switch strings.ToLower(strings.ReplaceAll(key, "_", "")) {
			case "processref", "apikey", "authorization", "token", "credential", "password", "secret", "accesstoken":
				delete(v, key)
			default:
				redactActivity(child)
			}
		}
	case []any:
		for _, child := range v {
			redactActivity(child)
		}
	}
}
