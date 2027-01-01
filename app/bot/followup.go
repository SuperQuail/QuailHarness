package bot

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

type followup struct{ number, action, text string }

var (
	commandLine    = regexp.MustCompile(`^(停止|接手|交还)[ \t]+([0-9]+)$`)
	appendLine     = regexp.MustCompile(`^给[ \t]*([0-9]+)[ \t]*追加(?:[ \t]*[:：][ \t]*|[ \t]+)([^\r\n]+)$`)
	statusLine     = regexp.MustCompile(`^([0-9]+)[ \t]*的进度[？?]?$`)
	controlHint    = regexp.MustCompile(`停止|接手|交还|追加|继续[ \t]*[0-9]`)
	commandActions = map[string]string{"停止": "cancel", "接手": "takeover", "交还": "handback"}
)

// Only the original, complete message can nominate a run. Never parse model output.
func parseFollowup(in Request) (followup, bool) {
	text := strings.TrimSpace(in.Text)
	if in.WorkspaceID != "" || strings.HasPrefix(text, "@") || deletion.MatchString(text) || unsafe.MatchString(text) {
		return followup{}, false
	}
	if m := statusLine.FindStringSubmatch(text); m != nil {
		return followup{m[1], "status", ""}, true
	}
	if m := commandLine.FindStringSubmatch(text); m != nil {
		return followup{m[2], commandActions[m[1]], ""}, true
	}
	if m := appendLine.FindStringSubmatch(text); m != nil {
		body := strings.TrimSpace(m[2])
		if body != "" && !question.MatchString(text) && !controlHint.MatchString(body) && !strings.ContainsAny(body, "@；;\r\n") {
			return followup{m[1], "append", body}, true
		}
	}
	return followup{}, controlHint.MatchString(text)
}

func controlReply(op operation) Reply {
	label := map[string]string{"append": "已提交追加内容", "cancel": "已请求停止", "takeover": "已由你接手", "handback": "已交还 Bot"}[op.Input.Action]
	if op.Failed != "" {
		label = op.Failed + "，请查询进度"
	}
	return Reply{Text: fmt.Sprintf("%02d %s。", op.Result.Number, label), Items: []Item{op.Result}}
}

func (s *Service) followup(ctx context.Context, h *thread, ts []Target, in Request, cmd followup) error {
	record := func(r Reply) error {
		h.Turns = append(h.Turns, Turn{Request: in, Reply: r})
		return s.save(ctx, h)
	}
	var selected *entry
	for i := range h.Entries {
		e := &h.Entries[i]
		if fmt.Sprintf("%02d", e.Item.Number) == cmd.number {
			if selected != nil {
				selected = nil
				break
			}
			selected = e
		}
	}
	if selected == nil || !selected.authorized(ts, "view") {
		r := Reply{Text: "未执行操作。请按回执编号选择一项，每次只发一条指令。"}
		for _, e := range h.Entries {
			if e.authorized(ts, "view") {
				r.Items = append(r.Items, e.Item)
			}
		}
		return record(r)
	}
	it := selected.Item
	if cmd.action == "status" {
		var current Item
		if s.cfg.ReadRun != nil {
			current = s.displayItem(ctx, it)
		} else {
			current = s.status(ctx, *selected, ts)
		}
		label := current.State
		if label == "Unverified" {
			label = "尚未核实，请打开会话查看"
		}
		return record(Reply{Text: cmd.number + " 的进度为 " + label + "。", Items: []Item{current}})
	}
	blocked := func(reason string) error {
		return record(Reply{Text: cmd.number + " 未执行。" + reason, Items: []Item{it}})
	}
	if !selected.authorized(ts, cmd.action) || it.RunID == "" {
		return blocked("请检查操作权限和派发结果。")
	}
	if it.Owner == "user" && cmd.action != "handback" {
		return blocked("你已接手，请先交还。")
	}
	if it.Owner != "user" && cmd.action == "handback" {
		return blocked("当前由 Bot 管理。")
	}
	control := Control{Key: in.Key, ItemID: it.ID, RunID: it.RunID, Version: it.Version, Action: cmd.action, Text: cmd.text}
	return s.startControl(ctx, h, *selected, control, &in)
}
