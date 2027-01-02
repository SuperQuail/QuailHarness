package approval

import (
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func priorTestTurn(id, state, text string) Turn {
	t := Turn{ID: id, SessionID: "session", TaskID: id, State: state}
	t.Input.Role, t.Input.Text = "user", text
	return t
}

func TestContinuationSeparatesStoppedBackgroundFromAuthority(t *testing.T) {
	typed := "Remove the old menu option."
	n := len(typed)
	prior := priorTestTurn("old", "Cancelled", typed+" ATTACHED_PAYLOAD")
	prior.UserStopped = true
	prior.UserTextBytes = &n
	correction := "Scope it to this project."
	l := len(correction)
	prior.Timeline = []Append{{Text: correction + " ATTACHED_PAYLOAD", UserTextBytes: &l}}
	retry := priorTestTurn("retry", "Failed", "继续")
	current := priorTestTurn("now", "Running", "继续")
	a, err := SessionInputs("now", 2, nil, []Turn{prior, retry, current}, nil, func(task string) ([]string, error) {
		if task != "retry" {
			t.Fatalf("read unexpected frame %q", task)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a.Active = []string{"继续", "不要修改文件"}
	users, key := a.Project()
	c := users.Context
	if c == nil || !c.Continuation || c.ResumedRun != "" || c.GoalInput != 0 || c.Background == nil || c.Background.State != "stopped" || !slices.Equal(c.Background.Inputs, []string{typed, correction}) || !slices.Equal(c.ConstraintInputs, []int{3}) {
		t.Fatalf("unexpected scope %+v", c)
	}
	if strings.Contains(string(raw(users.Items)), typed) || strings.Contains(string(raw(users)), "ATTACHED_PAYLOAD") {
		t.Fatal("stopped task granted authority or leaked an attachment")
	}
	a.Active = []string{"继续删除刚才说的旧菜单项"}
	explicit, next := a.Project()
	if next == key || explicit.Context.GoalInput != len(explicit.Items) || explicit.Context.ResumedRun != "" {
		t.Fatal(explicit)
	}
	a.Active = []string{"Check formatting instead."}
	fresh, _ := a.Project()
	if fresh.Context.Background != nil || fresh.Context.Continuation || strings.Contains(string(raw(fresh)), typed) {
		t.Fatal("revived a stopped task")
	}
}

func TestFailedTurnContinuationCarriesGoalCorrectionsAndCounts(t *testing.T) {
	first := priorTestTurn("original", "Failed", "Implement checks")
	first.Timeline = []Append{{Text: "Do not modify settings."}}
	first.FailedInputs = []string{"Do not modify settings.", "Also update the tests."}
	first.ApprovalProgress = &Progress{CompletedEdits: 3, ModifiedFiles: 2}
	current := priorTestTurn("active", "Running", "继续")
	for _, test := range []struct {
		state           string
		child, progress bool
	}{
		{"Failed", false, true}, {"Succeeded", false, false}, {"Unknown", false, false}, {"Failed", true, false}, {"Cancelled", false, false},
	} {
		first.State, first.ChildConversation = test.state, test.child
		a, err := SessionInputs("active", 0, nil, []Turn{first, current}, nil, func(string) ([]string, error) { return nil, nil })
		if err != nil {
			t.Fatal(err)
		}
		a.Active = []string{"继续"}
		users, key := a.Project()
		c := users.Context
		if (a.ResumedProgress() != nil) != test.progress || (c.ResumedRun != "") != test.progress {
			t.Fatalf("%+v %+v", test, c)
		}
		if !test.progress {
			continue
		}
		if c.GoalInput != 1 || users.Items[0].RunID != "original" || !slices.Equal(c.ConstraintInputs, []int{2}) || !slices.Equal(c.CorrectionInputs, []int{2, 3}) || a.ResumedProgress().CompletedEdits != 3 {
			t.Fatal(c, users)
		}
		a.Active = append(a.Active, "Do not run commands.")
		updated, k := a.Project()
		if k == key || updated.Context.ConstraintInputs[1] != 5 {
			t.Fatal("correction did not bind", updated)
		}
		a.Active = []string{"New task"}
		u, _ := a.Project()
		if u.Context.ResumedRun != "" || a.ResumedProgress() != nil || u.Context.GoalInput != len(u.Items) {
			t.Fatal("unrelated task resumed old work")
		}
	}
}

func TestConfirmationCannotSkipInterveningStoppedTurn(t *testing.T) {
	old := priorTestTurn("old", "Succeeded", "What could we change?")
	stop := priorTestTurn("stop", "Cancelled", "Another request.")
	stop.UserStopped = true
	current := priorTestTurn("now", "Running", "按这个方案做")
	messages := []core.Message{{Role: "user", RunID: "old", Seq: 1, Text: old.Input.Text}, {Role: "assistant", RunID: "old", Seq: 2, Text: "UNCONFIRMED_PLAN"}}
	a, err := SessionInputs("now", 2, messages, []Turn{old, stop, current}, nil, func(string) ([]string, error) { t.Fatal("unexpected frame"); return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	a.Active = []string{current.Input.Text}
	users, _ := a.Project()
	if users.Context.ConfirmedPlanInput != 0 || strings.Contains(string(raw(users)), "UNCONFIRMED_PLAN") {
		t.Fatal(users)
	}
}

func TestProgressUsesOnlyCurrentPairedReceipts(t *testing.T) {
	var frame []core.Message
	add := func(id, name, args, result string, failed bool) {
		def, ok := core.BuiltinTool(name)
		if !ok {
			t.Fatal(name)
		}
		frame = append(frame, core.Message{Role: "assistant", Parts: []core.Part{{Kind: "tool_call", CallID: id, Tool: def.Ref, Text: args}}},
			core.Message{Role: "tool", Parts: []core.Part{{Kind: "tool_result", CallID: id, Tool: def.Ref, Text: result, Failed: failed}}})
	}
	add("old", "edit_file", `{"path":"earlier"}`, "{}", false)
	add("1", "edit_file", `{"path":"private_name.go"}`, "{}", false)
	add("2", "edit_file", `{"path":"private_name.go"}`, "{}", false)
	add("3", "write_file", `{"path":"not_written"}`, "{}", true)
	add("4", "exec_command", `{"argv":["go","test","./app"]}`, `{"exit_code":1,"stdout":"PRIVATE_OUTPUT"}`, true)
	add("5", "exec_command", `{"argv":["npm","run","build"]}`, `{"job_id":"pending"}`, false)
	add("patch", "apply_patch", `{"patch":"omitted"}`, `{"paths":["private_name.go","another.go"]}`, false)
	add("6", "exec_command", `{"argv":["go","test","./app"]}`, `{"exit_code":0}`, false)
	frame[len(frame)-1].Role = "user"
	current := core.ToolCall{Tool: core.ToolRef{Name: "exec_command"}, Args: raw(command{Argv: []string{"npm", "run", "build"}})}
	p := VerifiedProgress(frame, 2, "active", current)
	if p == nil || p.CompletedEdits != 3 || p.ModifiedFiles != 2 || p.CompletedTests != 1 || *p.LastTestExitCode != 1 || p.CompletedBuilds != 0 || p.Phase != "verification" || strings.Contains(strings.ToLower(string(raw(p))), "private") {
		t.Fatal(p)
	}
}

func TestResumedRestrictionsCannotBeDroppedForBudget(t *testing.T) {
	old := priorTestTurn("failed", "Failed", "Implement checks.")
	old.Timeline = []Append{{Text: strings.Repeat("constraint ", 900) + "Do not change any settings."}}
	current := priorTestTurn("now", "Running", "继续")
	auth, err := SessionInputs(current.ID, 0, nil, []Turn{old, current}, nil, func(string) ([]string, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	auth.Active = []string{current.Input.Text}
	users, _ := auth.Project()
	if users.Omitted != 0 || len(users.Items) != 3 || !strings.Contains(users.Items[1].Text, "Do not change") {
		t.Fatal("lost restrictions beyond the historical input budget")
	}
	auth.Prior[1].Text = strings.Repeat("z", EvidenceBytes) + "Do not change settings."
	users, _ = auth.Project()
	if _, err = Build(Evidence{Args: raw(struct{}{}), Users: users}, core.ToolDef{}); err != ErrInputBudget {
		t.Errorf("expected budget failure, got %v", err)
	}
}

func TestFailedConfirmationCannotAdoptPlanFromBeforeStop(t *testing.T) {
	orig := priorTestTurn("first", "Succeeded", "Describe an option.")
	stop := priorTestTurn("stopped", "Cancelled", "Separate action")
	accept := priorTestTurn("failed", "Failed", "按这个方案做")
	now := priorTestTurn("current", "Running", "继续")
	transcript := []core.Message{{Role: "user", RunID: orig.ID, Seq: 1, Text: orig.Input.Text}, {Role: "assistant", RunID: orig.ID, Seq: 2, Text: "NOT_ADJACENT"}}
	auth, err := SessionInputs(now.ID, 2, transcript, []Turn{orig, stop, accept, now}, nil, func(string) ([]string, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	auth.Active = []string{now.Input.Text}
	u, _ := auth.Project()
	if strings.Contains(string(raw(u)), "NOT_ADJACENT") {
		t.Fatal("unelected plan crossed a stop")
	}
}

func TestResumeUsesLatestObservedProgressAndOriginalGoal(t *testing.T) {
	orig := priorTestTurn("orig", "Failed", "Implement a local check.")
	orig.ApprovalProgress = &Progress{CompletedEdits: 4}
	retry := priorTestTurn("retry", "Failed", "继续")
	retry.ApprovalProgress = &Progress{CompletedTests: 2}
	now := priorTestTurn("now", "Running", "继续")
	auth, err := SessionInputs(now.ID, 0, nil, []Turn{orig, retry, now}, nil, func(string) ([]string, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	auth.Active = []string{now.Input.Text}
	u, _ := auth.Project()
	if u.Context.ResumedRun != "orig" || u.Context.GoalInput != 1 || auth.ResumedProgress() != retry.ApprovalProgress {
		t.Fatal("lost original goal or latest progress")
	}
}
