package workbench

import (
	"context"

	"github.com/superquail/quailharness/app"
)

// Fetch only the selected delegation and its public report. Reading a report
// must not consume it on behalf of the parent or expose the worker's context.
func (h *host) agentDetail(ctx context.Context, e *app.Engine, q request) (object, error) {
	s, err := h.activitySession(ctx, e, q)
	if err != nil {
		return nil, err
	}
	child, err := s.AgentDetailAfter(ctx, q.RunID, q.TaskID, q.After)
	if err != nil {
		return nil, err
	}
	if s.Scope != q.WorkspaceID {
		if err := h.checkDispatch(ctx, q.WorkspaceID, s.SessionInfo, child.Run); err != nil {
			return nil, err
		}
	}
	detail := object{"goal": child.Goal, "criteria": child.Criteria, "model": h.models().label(child.ModelID), "contextUsage": child.ContextUsage, "messages": agentLines(child.Messages)}
	detail["cursor"], detail["reset"] = child.Run.Cursor, child.Reset
	if r := child.Report; r != nil {
		detail["report"] = object{
			"conclusion": r.Conclusion, "changes": r.Changes, "evidence": r.Evidence,
			"ran": r.Ran, "notRun": r.NotRun, "questions": r.Questions, "blockers": r.Blockers,
		}
	}
	return detail, nil
}

func agentLines(messages []app.AgentLine) []object {
	lines := make([]object, 0, len(messages))
	for _, msg := range messages {
		text := msg.Text
		if msg.Sender == "failure" {
			text = agentFailure(text)
		}
		line := object{"id": msg.ID, "sender": msg.Sender, "seq": msg.Seq, "text": text, "reasoningKind": msg.ReasoningKind}
		if msg.TurnID != "" {
			line["turnID"] = msg.TurnID
		}
		lines = append(lines, line)
	}
	return lines
}

func agentFailure(code string) string {
	switch code {
	case "model_disabled":
		return "所选模型未启用"
	case "model_missing":
		return "找不到模型配置"
	case "model_auth":
		return "模型认证失败"
	case "model_rate_limit":
		return "模型请求受到限制"
	case "model_connection":
		return "无法连接模型服务"
	case "context_exceeded":
		return "超出模型上下文限制"
	case "budget_exceeded":
		return "已达到任务预算上限"
	case "step_limit":
		return "已达到子任务模型调用步数上限"
	case "user_stopped":
		return "已由用户停止"
	case "parent_stopped":
		return "主任务已停止"
	case "child_terminal":
		return "子任务已结束"
	case "child_not_running":
		return "子任务当前无法接收消息"
	case "cancelled":
		return "已停止"
	case "denied":
		return "操作未获授权"
	case "limit":
		return "已达到任务执行限制"
	}
	return "子任务执行失败"
}
