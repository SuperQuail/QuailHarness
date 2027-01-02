package bot

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func (t Target) allows(action string) bool {
	return t.ID != "" && (t.Actions == nil || slices.Contains(t.Actions, action))
}
func target(ts []Target, id string) Target {
	var out Target
	for _, t := range ts {
		if id != "" && t.ID == id {
			if out.ID != "" {
				return Target{}
			}
			out = t
		}
	}
	return out
}
func (e entry) authorized(ts []Target, action string) bool {
	return e.authorizedTarget(target(ts, e.Item.WorkspaceID), action)
}
func (e entry) authorizedTarget(t Target, action string) bool {
	old := e.Target
	return t.allows(action) && old.ID == e.Item.WorkspaceID && old.ProjectID == e.Item.ProjectID &&
		old.Generation == e.Item.Generation && old.Grant == e.Item.Grant && old.Host == e.Item.Host &&
		t.ProjectID == old.ProjectID && t.Generation == old.Generation && t.Grant == old.Grant && t.Host == old.Host && t.Root == old.Root
}
func (e entry) visible(ts []Target) Item {
	if e.authorized(ts, "view") {
		return e.Item
	}
	return Item{ID: e.Item.ID, Number: e.Item.Number, State: "Restricted"}
}
func filter(r *Reply, ts []Target, entries []entry) {
	filterReply(r, ts, func(it Item) bool {
		return it.Number > 0 && it.Number <= len(entries) && entries[it.Number-1].Item.ID == it.ID && entries[it.Number-1].authorized(ts, "view")
	})
}
func filterReply(r *Reply, ts []Target, visible func(Item) bool) {
	for i, it := range r.Items {
		if !visible(it) {
			r.Items[i] = Item{ID: it.ID, Number: it.Number, State: "Restricted"}
			if len(r.Items) == 1 && strings.HasPrefix(r.Text, fmt.Sprintf("%02d ", it.Number)) {
				r.Text = "当前无权查看此任务。"
			}
		}
	}
	r.Choices = slices.DeleteFunc(r.Choices, func(id string) bool { return !target(ts, id).allows("dispatch") })
	r.Delete = slices.DeleteFunc(r.Delete, func(d DeleteScope) bool {
		t := target(ts, d.WorkspaceID)
		return !t.allows("preview") || t.ProjectID != d.ProjectID || t.Generation != d.Generation || t.Grant != d.Grant
	})
}
func (s *Service) engine(ctx context.Context, id string) (*app.Engine, error) {
	e, err := s.cfg.Engine(ctx, id)
	if err == nil && e == nil {
		return nil, core.ErrNotFound
	}
	return e, err
}
func (s *Service) status(ctx context.Context, e entry, ts []Target) Item {
	it := e.visible(ts)
	if it.RunID == "" {
		return it
	}
	eng, err := s.engine(ctx, it.WorkspaceID)
	if err == nil {
		r, err := eng.Runs().Status(ctx, it.RunID)
		if err == nil && r.SessionID == it.SessionID && r.TaskID == it.TaskID {
			it.State, it.WaitReason = r.State, r.WaitReason
			return it
		}
		if errors.Is(err, core.ErrNotFound) {
			it.State, it.WaitReason = "Deleted", "会话已删除"
			return it
		}
	}
	it.State, it.WaitReason = "Unavailable", "无法核实运行状态"
	return it
}
func (s *Service) list(ctx context.Context, h *thread, ts []Target) []Item {
	items := make([]Item, 0, len(h.Entries))
	for _, e := range h.Entries {
		items = append(items, s.status(ctx, e, ts))
	}
	return items
}
func (s *Service) List(ctx context.Context) ([]Item, error) {
	h, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	ts, err := s.cfg.Targets(ctx)
	if err != nil {
		return nil, err
	}
	return s.list(ctx, &h, ts), ctx.Err()
}

func fits(limit, cost app.Budget) bool {
	ok := func(l, n int64) bool { return l >= 0 && n >= 0 && (l == 0 || n > 0 && n <= l) }
	return ok(limit.MicroUSD, cost.MicroUSD) && ok(limit.Calls, cost.Calls) && ok(limit.Tokens, cost.Tokens) && ok(limit.Seconds, cost.Seconds)
}

// Reserve the entire per-run ceiling. A new session cannot reset the thread cap.
func reserve(left *app.Budget, b app.Budget) bool {
	if !fits(*left, b) {
		return false
	}
	sub := func(v *int64, n int64) {
		if *v > 0 {
			*v -= n
			if *v == 0 {
				*v = -1
			}
		}
	}
	sub(&left.MicroUSD, b.MicroUSD)
	sub(&left.Calls, b.Calls)
	sub(&left.Tokens, b.Tokens)
	sub(&left.Seconds, b.Seconds)
	return true
}
func (s *Service) admit(ctx context.Context, h *thread, e entry, ts []Target) string {
	t := target(ts, e.Item.WorkspaceID)
	if !e.authorized(ts, "dispatch") || !fits(t.Budget, e.Item.Budget) {
		return "目标未授权或配置已改变"
	}
	if e.Item.Mode == core.WorkspaceWrite && t.Mode != core.WorkspaceWrite {
		return "没有写入权限"
	}
	left := s.cfg.TotalBudget
	active := 0
	for _, other := range h.Entries {
		if other.Item.RunID == "" {
			continue
		}
		if !reserve(&left, other.Item.Budget) {
			return "总预算不足"
		}
		writer := e.Item.Mode == core.WorkspaceWrite && other.Item.Mode == core.WorkspaceWrite && (other.Item.WorkspaceID == t.ID || t.Root != "" && t.Root == other.Target.Root && t.Host == other.Target.Host)
		if !writer && s.cfg.MaxActive == 0 {
			continue
		}
		switch s.status(ctx, other, ts).State {
		case "Succeeded", "Failed", "Cancelled", "Partial", "Deleted":
			continue
		}
		if writer {
			return "已有写入任务，需独立工作区"
		}
		active++
	}
	if s.cfg.MaxActive > 0 && active >= s.cfg.MaxActive {
		return "已达到并发上限"
	}
	if !reserve(&left, e.Item.Budget) {
		return "总预算不足"
	}
	return ""
}
func (s *Service) deliver(ctx context.Context, h *thread) error {
	turn := &h.Turns[len(h.Turns)-1]
	for i := range h.Entries {
		e := &h.Entries[i]
		it := &e.Item
		if it.SourceKey != turn.Request.Key || it.State != "Pending" {
			continue
		}
		ts, err := s.cfg.Targets(ctx)
		if err != nil {
			return err
		}
		reason := s.admit(ctx, h, *e, ts)
		if reason == "" {
			eng, err := s.engine(ctx, it.WorkspaceID)
			if err != nil {
				reason = "工作区不可用"
			} else {
				run, err := eng.StartBotSession(ctx, app.BotSession{ItemID: it.ID, Principal: s.cfg.Principal, SourceKey: it.SourceKey, WorkspaceID: it.WorkspaceID, Generation: it.Generation, Grant: it.Grant, Scope: it.ProjectID, Title: it.Title, Text: e.Text, Mode: it.Mode, Budget: it.Budget})
				if err != nil {
					reason = "目标拒绝受理"
					if errors.Is(err, core.ErrBusy) {
						reason = "工作区忙"
					}
				} else {
					it.SessionID, it.RunID, it.TaskID, it.State, it.WaitReason = run.SessionID, run.ID, run.TaskID, run.State, run.WaitReason
				}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var changed Item
		if reason != "" {
			it.State, it.WaitReason = "Failed", reason
		} else {
			changed = *it
		}
		if err := s.saveItem(ctx, h, changed); err != nil {
			return err
		}
	}
	var n int
	for _, e := range h.Entries {
		if e.Item.SourceKey == turn.Request.Key {
			turn.Reply.Items = append(turn.Reply.Items, e.Item)
			if e.Item.RunID != "" {
				n++
			}
		}
	}
	turn.Reply.Text = fmt.Sprintf("已受理 %d 项，失败 %d 项。", n, len(turn.Reply.Items)-n)
	var numbers []string
	for _, it := range turn.Reply.Items {
		numbers = append(numbers, fmt.Sprintf("%02d", it.Number))
	}
	turn.Reply.Text += "派发编号 " + strings.Join(numbers, " / ") + "。"
	if len(turn.Reply.Choices) > 0 {
		turn.Reply.Text += "请为其余任务选择工作区。"
	}
	return s.save(ctx, h)
}

func (s *Service) Send(ctx context.Context, in Request) (Reply, error) {
	return s.send(ctx, in, nil)
}

// SendStream emits cumulative chat previews. Only the returned reply is a
// receipt. A failed consumer cancels the model and aborts the uncommitted turn.
func (s *Service) SendStream(ctx context.Context, in Request, emit func(string) error) (Reply, error) {
	if emit == nil {
		return Reply{}, core.ErrInvalid
	}
	return s.send(ctx, in, emit)
}

func (s *Service) send(ctx context.Context, in Request, emit func(string) error) (out Reply, err error) {
	if in.Supplement != "" || strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.Text) == "" || in.Mode != "" && in.Mode != core.ReadOnly && in.Mode != core.WorkspaceWrite {
		return out, core.ErrInvalid
	}
	err = s.write(ctx, func(h *thread) error {
		if err := h.reservedKey(in.Key); err != nil {
			return err
		}
		ts, err := s.cfg.Targets(ctx)
		if err != nil {
			return err
		}
		for _, turn := range h.Turns {
			if turn.Request.Key == in.Key {
				if !turn.Request.matches(in) {
					return core.ErrConflict
				}
				out = turn.Reply
				filter(&out, ts, h.Entries)
				return nil
			}
		}
		if h.Active != nil {
			return core.ErrBusy
		}
		if _, ok := h.Controls[in.Key]; ok {
			return core.ErrConflict
		}
		if cmd, ok := parseFollowup(in); ok {
			if err := s.followup(ctx, h, ts, in, cmd); err != nil {
				return err
			}
			out = h.Turns[len(h.Turns)-1].Reply
			filter(&out, ts, h.Entries)
			return nil
		}
		reply, jobs, err := s.decide(ctx, in, h, ts, emit, nil)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.commitDecision(ctx, h, in, ts, reply, jobs); err != nil {
			return err
		}
		out = h.Turns[len(h.Turns)-1].Reply
		filter(&out, ts, h.Entries)
		return nil
	})
	return out, err
}

func (s *Service) commitDecision(ctx context.Context, h *thread, in Request, ts []Target, reply Reply, jobs []job) error {
	for _, job := range jobs {
		t := target(ts, job.WorkspaceID)
		mode := in.Mode
		if mode == "" || readOnly(job.Text) {
			mode = core.ReadOnly
		}
		title := []rune(job.Text)
		title = title[:min(48, len(title))]
		it := Item{ID: rand.Text(), Number: len(h.Entries) + 1, WorkspaceID: job.WorkspaceID, SourceKey: in.Key, ProjectID: t.ProjectID, Host: t.Host, Generation: t.Generation, Grant: t.Grant, Mode: mode, Budget: t.Budget, Title: string(title), Owner: "bot", Version: 1, State: "Pending"}
		if !t.allows("dispatch") {
			it.State, it.WaitReason = "Failed", "目标未授权"
		}
		h.Entries = append(h.Entries, entry{it, t, job.Text})
	}
	turn := Turn{Request: in, Reply: reply}
	if d := h.Active; d != nil && d.Request == in {
		turn.SupplementBreaks = d.supplementBreaks()
		h.closeDraft(d, "Succeeded")
	}
	h.Turns = append(h.Turns, turn)
	if err := s.save(ctx, h); err != nil {
		return err
	}
	if len(jobs) > 0 {
		if err := s.deliver(ctx, h); err != nil {
			return err
		}
	}
	return nil
}
