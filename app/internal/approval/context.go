package approval

import (
	"slices"
	"strings"
)

// Indices are one-based references into users.items, kept in chronological
// order. They index the original typed text, not a model-generated summary.
type TaskContext struct {
	Continuation       bool        `json:"continuation"`
	GoalInput          int         `json:"goalInput,omitempty"`
	ConstraintInputs   []int       `json:"constraintInputs,omitempty"`
	CorrectionInputs   []int       `json:"correctionInputs,omitempty"`
	ConfirmedPlanInput int         `json:"confirmedPlanInput,omitempty"`
	ResumedRun         string      `json:"resumedFailedRun,omitempty"`
	Background         *Background `json:"backgroundOnly,omitempty"`
}

type Background struct {
	RunID     string   `json:"runId"`
	State     string   `json:"state"`
	Inputs    []string `json:"inputs,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

type priorTurn struct {
	runID, state string
	inputs       []string
	progress     *Progress
}

// A language match selects context only. It never issues or extends a grant.
func continuation(text string) (bool, bool) {
	s := strings.Trim(strings.ToLower(text), " \t\n\r.。！!")
	for _, word := range []string{"继续", "接着做", "接着来", "请继续", "继续吧", "继续执行", "continue", "please continue", "keep going", "resume", "go on"} {
		if s == word {
			return true, true
		}
	}
	return strings.HasPrefix(s, "继续") || strings.HasPrefix(s, "请继续") || strings.HasPrefix(s, "continue ") || strings.HasPrefix(s, "continue,") || strings.HasPrefix(s, "resume "), false
}

// Only an adjacent chain of unfinished main turns can be resumed. A bare
// retry after provider failure does not obscure the original request. Never
// look past a completed task, stop, child conversation or ambiguous outcome.
func previousTurn(current string, turns []Turn) priorTurn {
	pos := slices.IndexFunc(turns, func(t Turn) bool { return t.ID == current })
	var latest *Progress
	for i := pos - 1; i >= 0; i-- {
		t := turns[i]
		if t.ChildConversation || t.Input.Role != "user" || t.SessionID != turns[pos].SessionID {
			break
		}
		text := TypedText(t.Input.Text, t.UserTextBytes)
		if t.UserStopped || t.State == "Cancelled" || t.State == "Unknown" {
			state := t.State
			if t.UserStopped {
				state = "stopped"
			}
			inputs := []string{text}
			inputs = append(inputs, Appends(t.Timeline, nil)...)
			return priorTurn{runID: t.ID, state: state, inputs: inputs}
		}
		if t.State != "Failed" || text == "" {
			break
		}
		// Keep the newest measured progress across consecutive retries.
		// Summing the attempts could count the same files twice.
		if latest == nil && t.ApprovalProgress != nil {
			latest = t.ApprovalProgress
		}
		if _, bare := continuation(text); bare {
			continue
		}
		return priorTurn{runID: t.ID, state: "Failed", progress: latest}
	}
	return priorTurn{}
}

func (prev priorTurn) background() *Background {
	bg := &Background{State: prev.state, RunID: prev.runID}
	const maxBackground = 1536
	for i, text := range prev.inputs {
		if i != 0 && i != len(prev.inputs)-1 {
			bg.Truncated = true
			continue
		}
		if text == "" {
			continue
		}
		clipped, cut := Clip(text, maxBackground/2)
		safe, masked := redact(clipped)
		bg.Truncated = bg.Truncated || cut || masked
		bg.Inputs = append(bg.Inputs, safe)
	}
	return bg
}

func (a TaskAuthorization) context() TaskContext {
	var c TaskContext
	if len(a.Active) == 0 {
		return c
	}
	c.Continuation, _ = continuation(a.Active[0])
	if c.Continuation && a.previous.runID != "" {
		if a.previous.state == "Failed" {
			c.ResumedRun = a.previous.runID
		} else {
			c.Background = a.previous.background()
		}
	}
	return c
}

func (c *TaskContext) index(items []EvidenceUser) {
	for i, item := range items {
		index := i + 1
		switch item.Source {
		case "current_task":
			if _, bare := continuation(item.Text); !bare {
				c.GoalInput = index
			}
		case "earlier_turn":
			if c.ResumedRun != "" && item.RunID == c.ResumedRun {
				c.GoalInput = index
			}
		case "correction", "earlier_correction":
			c.CorrectionInputs = append(c.CorrectionInputs, index)
		}
		if item.PlanReference != "" && (item.Source == "current_task" || c.ResumedRun != "" && item.RunID == c.ResumedRun) {
			c.ConfirmedPlanInput = index
		}
		if hasConstraint(item.Text) || QueryNeedsReview(item.Text) {
			c.ConstraintInputs = append(c.ConstraintInputs, index)
		}
	}
}

// ResumedProgress excludes stopped, completed and unrelated tasks. A prior
// run only contributes counters, never filenames, commands or raw output.
func (a TaskAuthorization) ResumedProgress() *Progress {
	if len(a.Active) == 0 || !Continues(a.Active[0]) || a.previous.state != "Failed" {
		return nil
	}
	return a.previous.progress
}

// Continues selects the preceding scope for conservative fast-path checks.
func Continues(text string) bool {
	yes, _ := continuation(text)
	return yes
}
