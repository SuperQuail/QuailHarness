package approval

import (
	"cmp"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Direct appends and verified child messages use no host identity in the
// inbox. Parent instructions and runtime notices retain an ID or RunID.
func InboxText(m core.Message) (string, bool) {
	if m.Role == "user" && m.ID == "" && m.RunID == "" && m.Text != "" {
		return m.Text, true
	}
	return "", false
}

// UserInput is one consumed user Inbox input together with the
// session message sequence it belongs to. Its position within the slice is the
// order among inputs consumed in the same turn.
type UserInput struct {
	Text string
	Seq  int64
	// In durable logs a nonempty RunID replaces an attachment-bearing input.
	// The projection also associates ordinary inputs with their origin.
	RunID       string `json:",omitempty"`
	Correction  bool   `json:",omitempty"`
	planBlocked bool   // another run intervened before this input
}

// ConfirmsPlan selects untrusted context only, never an approval rule.
// A bare continuation preserves user instructions without adopting a reply.
func ConfirmsPlan(s string) bool {
	s = strings.Trim(strings.ToLower(strings.TrimSpace(s)), ".!。！ ")
	for _, prefix := range []string{"按这个方案", "按照这个方案", "按上述方案", "按照上述方案", "就按这个方案", "按你说的方案"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			for _, action := range []string{"执行", "做", "实现", "实施", "修改", "重构", "开发", "落地"} {
				if strings.HasPrefix(strings.TrimSpace(rest), action) {
					return true
				}
			}
		}
	}
	switch s {
	case "可以", "好的", "按你说的做", "就按你说的做", "按计划执行", "好的，就按这个方案做", "实施这个方案", "按你说的改", "go ahead with the plan", "implement the plan", "proceed with the plan", "do as proposed":
		return true
	}
	return false
}

// TaskAuthorization is projected from the original run input, user-only
// append log and session transcript, independently of model compaction.
// Plans are untrusted context and are attached only to explicit references.
type TaskAuthorization struct {
	Current  string
	previous priorTurn
	Prior    []UserInput
	Active   []string
	Plans    map[int64]string
}

func (a TaskAuthorization) Project() (EvidenceUsers, string) {
	a.Prior = slices.Clone(a.Prior)
	slices.SortStableFunc(a.Prior, func(x, y UserInput) int { return cmp.Compare(x.Seq, y.Seq) })
	a.Prior = slices.Compact(a.Prior)
	users := a.users()
	return users, digest(raw([]any{a.Prior, a.Active, users}))
}

func plan(s string) string {
	text, _ := Clip(s, 2048)
	text, _ = redact(text)
	return text
}

// Rank prior turns only to allocate the bounded context. A match never
// authorizes an operation. Keep chronology so later corrections take priority.
func priorInputs(prior []UserInput, plans map[int64]string, resumed string) EvidenceUsers {
	users := EvidenceUsers{Available: true, Items: []EvidenceUser{}}
	const budget = 8 << 10
	remaining := budget
	selected := map[int]EvidenceUser{}
	firstResumed := -1
	if resumed != "" {
		firstResumed = slices.IndexFunc(prior, func(in UserInput) bool { return in.RunID == resumed })
	}
	take := func(i int) {
		if i < 0 || i >= len(prior) || prior[i].Text == "" {
			return
		}
		if _, ok := selected[i]; ok {
			return
		}
		in := prior[i]
		// The active failed goal and its corrections are required evidence.
		// If they exceed the full prompt budget, fail instead of silently
		// permitting a continuation whose restrictions were not delivered.
		required := firstResumed >= 0 && i >= firstResumed && (in.RunID == resumed || in.Correction)
		if !required && len(in.Text) > remaining {
			return
		}
		item := EvidenceUser{Text: in.Text, Source: "earlier_turn", RunID: in.RunID, Seq: in.Seq}
		if in.Correction {
			item.Source = "earlier_correction"
		} else if !in.planBlocked && ConfirmsPlan(in.Text) {
			item.PlanReference = plan(plans[in.Seq-1])
		}
		if n := len(raw(item)); required || n <= remaining {
			remaining -= n
			selected[i] = item
		}
	}
	if firstResumed >= 0 {
		for i := firstResumed; i < len(prior); i++ {
			if prior[i].RunID == resumed || prior[i].Correction {
				take(i)
			}
		}
	}
	take(len(prior) - 1)
	for i := len(prior) - 1; i >= 0; i-- {
		if !prior[i].planBlocked && !prior[i].Correction && ConfirmsPlan(prior[i].Text) && plans[prior[i].Seq-1] != "" {
			take(i)
			break
		}
	}
	for i := len(prior) - 1; i >= 0; i-- {
		if hasConstraint(prior[i].Text) {
			take(i)
		}
	}
	take(0)
	for i := len(prior) - 1; i >= 0; i-- {
		take(i)
	}
	for i, in := range prior {
		if item, ok := selected[i]; ok {
			users.Items = append(users.Items, item)
		} else if in.Text != "" {
			users.Omitted++
		}
	}
	return users
}

func hasConstraint(text string) bool {
	text = strings.ToLower(text)
	for _, word := range []string{"不要", "不能", "不得", "禁止", "不允许", "仅限", "只允许", "不修改", "只分析", "先别", "do not ", "don't ", "must not ", "never ", "only ", "without "} {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

// Current inputs are never clipped or evicted to make a tool call fit.
func Authorization(prior []UserInput, active []string, plans map[int64]string) EvidenceUsers {
	return (TaskAuthorization{Prior: prior, Active: active, Plans: plans}).users()
}

func (a TaskAuthorization) users() EvidenceUsers {
	ctx := a.context()
	users := priorInputs(a.Prior, a.Plans, ctx.ResumedRun)
	for i, text := range a.Active {
		if text == "" {
			continue
		}
		item := EvidenceUser{Text: text, Source: "correction", RunID: a.Current}
		if i == 0 {
			item.Source = "current_task"
			if ConfirmsPlan(text) {
				item.PlanReference = plan(a.Plans[-1])
			}
		}
		users.Items = append(users.Items, item)
	}
	ctx.index(users.Items)
	users.Context = &ctx
	return users
}

// QueryNeedsReview only narrows the fast path. Language matching is never
// sufficient to infer a grant or to resolve conflicting instructions.
func QueryNeedsReview(text string) bool {
	if ReadNeedsReview(text) {
		return true
	}
	s := strings.ToLower(text)
	for _, restriction := range []string{"no shell", "no commands", "no tools", "不运行", "不执行", "不调用", "不使用命令", "别运行", "别执行"} {
		if strings.Contains(s, restriction) {
			return true
		}
	}
	if hasConstraint(s) {
		for _, word := range []string{"命令", "工具", "终端", "脚本", "读取", "执行", "运行", "command", "shell", "terminal", "tool", "execute", "run ", "read ", "git", "powershell", "pwsh"} {
			if strings.Contains(s, word) {
				return true
			}
		}
	}
	return false
}

// Only narrow automatic reads. The reviewer interprets the precise scope.
func ReadNeedsReview(text string) bool {
	s := strings.ToLower(text)
	for _, restriction := range []string{"no tools", "do not read", "don't read", "do not open", "don't open", "no file access", "do not use tools", "don't use tools", "禁止读取", "禁止访问", "不要读", "不能读", "别读", "不读取", "不得读", "不允许读", "不要打开", "不要访问", "禁止使用工具", "不使用工具", "不要使用工具", "不调用工具", "不要调用工具"} {
		if strings.Contains(s, restriction) {
			return true
		}
	}
	return false
}
