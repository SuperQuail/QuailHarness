package app

import (
	"errors"
	"slices"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestLedgerManualCompletionAndRetry(t *testing.T) {
	ctx := integrationContext(t)
	e, root := seedManualTasks(t)
	first, err := e.Tasks().Create(ctx, TaskSpec{ParentID: root.ID, Goal: "first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.Tasks().Create(ctx, TaskSpec{ParentID: root.ID, Goal: "second"})
	if err != nil {
		t.Fatal(err)
	}
	dependent, err := e.Tasks().Create(ctx, TaskSpec{ParentID: root.ID, Goal: "after both", Dependencies: []string{first.ID, second.ID}})
	if err != nil || dependent.State != "Queued" {
		t.Fatal(dependent, err)
	}
	complete := TaskCompletion{TaskID: root.ID, State: "Succeeded", Note: "checked", Evidence: []string{"source.go:10"}}
	if _, err = e.FinishTask(ctx, complete, Expect(root.Version)); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	complete.TaskID = dependent.ID
	if _, err = e.FinishTask(ctx, complete, Expect(dependent.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	complete.TaskID = first.ID
	if _, err = e.FinishTask(ctx, complete); !errors.Is(err, core.ErrVersionRequired) {
		t.Fatal(err)
	}
	invalid := complete
	invalid.Evidence = nil
	if _, err = e.FinishTask(ctx, invalid, Expect(first.Version)); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	finished, err := e.FinishTask(ctx, complete, Expect(first.Version), Key("first"))
	if err != nil || finished.State != "Succeeded" || !slices.Equal(finished.Evidence, complete.Evidence) {
		t.Fatal(finished, err)
	}
	if replay, err := e.FinishTask(ctx, complete, Expect(first.Version), Key("first")); err != nil || replay.Version != finished.Version {
		t.Fatal(replay, err)
	}
	failed, err := e.FinishTask(ctx, TaskCompletion{TaskID: second.ID, State: "Failed", Note: "failed", Evidence: []string{"log:2"}}, Expect(second.Version))
	if err != nil || failed.State != "Failed" {
		t.Fatal(failed, err)
	}
	if waiting, err := e.Tasks().Get(ctx, dependent.ID); err != nil || waiting.State != "Queued" {
		t.Fatal(waiting, err)
	}
	retry, err := e.Tasks().Retry(ctx, second.ID, Expect(failed.Version))
	if err != nil || retry.Number != 2 {
		t.Fatal(retry, err)
	}
	again, err := e.Tasks().Get(ctx, second.ID)
	if err != nil || again.Note != "" || len(again.Evidence) != 0 {
		t.Fatal(again, err)
	}
	complete.TaskID = again.ID
	if _, err = e.FinishTask(ctx, complete, Expect(again.Version)); err != nil {
		t.Fatal(err)
	}
	if ready, err := e.Tasks().Get(ctx, dependent.ID); err != nil || ready.State != "Running" || ready.WaitReason != "" || ready.Version != dependent.Version+1 {
		t.Fatal(ready, err)
	}
	old, err := read[Attempt](ctx, e, "attempts", attemptKey(taskRow{Task: second, Attempt: 1}))
	if err != nil || old.State != "Failed" {
		t.Fatal(old, err)
	}
}

func TestLedgerRetryChildBeforeParentConsumes(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			exerciseLedgerRetry(t, backend == "sqlite")
		})
	}
}

func exerciseLedgerRetry(t *testing.T, persistent bool) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport)}
	if persistent {
		cfg.DataDir = t.TempDir()
	}
	e := mustOpen(t, cfg)
	run, parent := startAgentRun(t, ctx, e, calls)
	manual, err := e.Tasks().Create(ctx, TaskSpec{ParentID: run.TaskID, Goal: "verify command"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.FinishTask(ctx, TaskCompletion{TaskID: manual.ID, State: "Succeeded", Note: "inspected", Evidence: []string{"command.log"}}, Expect(manual.Version)); err != nil {
		t.Fatal(err)
	}
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "try"})
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, true)
	dependent, err := e.Tasks().Create(ctx, TaskSpec{ParentID: run.TaskID, Goal: "check child", Dependencies: []string{child.TaskID}})
	if err != nil || dependent.State != "Queued" {
		t.Fatal(dependent, err)
	}
	// Invalid model proposal. No side effect has been dispatched.
	first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("invalid", "absent", "{}")}}
	original, err := e.Agents().WaitAll(ctx, []string{child.ID})
	if err != nil || original[0].State != "Failed" {
		t.Fatal(original, err)
	}
	task, err := e.Tasks().Get(ctx, child.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := e.Tasks().Retry(ctx, child.TaskID, Expect(task.Version), Key("second"))
	if err != nil || attempt.Number != 2 || attempt.State != "Running" {
		t.Fatal(attempt, err)
	}
	next := calls.next(t, ctx, true)
	if len(next.req.Messages) != 1 || next.req.Messages[0].Text != "try" {
		t.Fatal(next.req.Messages)
	}
	if replay, err := e.Tasks().Retry(ctx, child.TaskID, Expect(task.Version), Key("second")); err != nil || replay != attempt {
		t.Fatal(replay, err)
	}
	next.answer <- core.Reply{Text: `{"summary":"retry worked"}`}
	outcomes, err := e.Agents().WaitAll(ctx, []string{child.ID})
	if err != nil || outcomes[0].State != "Succeeded" || outcomes[0].Consumed.Calls != 2 {
		t.Fatal(outcomes, err)
	}
	ready, err := e.Tasks().Get(ctx, dependent.ID)
	if err != nil || ready.State != "Running" {
		t.Fatal(ready, err)
	}
	if _, err := e.FinishTask(ctx, TaskCompletion{TaskID: ready.ID, State: "Succeeded", Note: "inspected", Evidence: []string{"summary"}}, Expect(ready.Version)); err != nil {
		t.Fatal(err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "retry worked", "Succeeded")
	bills, err := e.UsageRecords(ctx, run.ID, Page{})
	if err != nil || len(bills.Items) != 4 {
		t.Fatal(bills, err)
	}
	states := map[int]string{}
	for _, att := range bucketRows[Attempt](t, e, "attempts") {
		if att.TaskID == task.ID {
			states[att.Number] = att.State
		}
	}
	if states[1] != "Failed" || states[2] != "Succeeded" {
		t.Fatal(states)
	}
}

func TestLedgerRejectRetryAfterDelivery(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, parent := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "try"})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true).answer <- core.Reply{Calls: []core.ProposedCall{callForTest("invalid", "absent", "{}")}}
	parent.answer <- core.Reply{Text: "summary draft"}
	summary := calls.next(t, ctx, false)
	if _, err := e.Tasks().Retry(ctx, child.TaskID); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	summary.answer <- core.Reply{Text: "partial"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Partial" {
		t.Fatal(result, err)
	}
}
