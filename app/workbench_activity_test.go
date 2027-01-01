package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestActivityDelegatedWorker(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, _ := startAgentRun(t, ctx, e, calls)
	s, err := e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "verify"})
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, true)
	if _, err := e.Tasks().Create(ctx, TaskSpec{ParentID: worker.TaskID, Goal: "manual"}); err != nil {
		t.Fatal(err)
	}
	task, err := e.Tasks().Update(ctx, Progress{TaskID: worker.TaskID, Note: "checking"}, Expect(1))
	if err != nil {
		t.Fatal(err)
	}
	activity := func() Activity {
		t.Helper()
		list, err := s.SessionActivity(ctx, []string{run.ID})
		if err != nil || len(list) != 2 || list[0].Agent == nil || list[1].Agent != nil {
			t.Fatalf("worker and manual task: %+v, %v", list, err)
		}
		return list[0]
	}
	a := activity()
	if a.State != "Running" || a.TaskID != worker.TaskID || a.Agent.ParentID != run.TaskID ||
		a.Agent.Version != task.Version || a.Agent.Note != task.Note || a.Agent.Started.IsZero() {
		t.Fatal(a, a.Agent)
	}
	if _, err := e.Agents().Send(ctx, worker.ID, "stale", Expect(1)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("stale instruction", err)
	}
	if _, err := e.Agents().Interrupt(ctx, worker.ID, "stale", Expect(1)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("stale stop", err)
	}
	if rec, err := e.Agents().Send(ctx, worker.ID, "follow up on this", Expect(task.Version)); err != nil || rec.State != "Accepted" {
		t.Fatal("guarded user message not queued", rec, err)
	}
	if got := activity(); got.State != "Running" || len(got.Agent.Messages) != 0 || got.Agent.LastSeq <= a.Agent.LastSeq {
		t.Fatal("unexpected worker state or private text in the overview", got, got.Agent)
	}
	detail, err := s.AgentDetail(ctx, run.ID, task.ID)
	if err != nil || len(detail.Messages) != 1 || detail.Messages[0].Sender != "user" || detail.Messages[0].Text != "follow up on this" {
		t.Fatal("missing private message in child detail", detail.Messages, err)
	}
	if _, err := e.Agents().Interrupt(ctx, worker.ID, "stop", Expect(task.Version)); err != nil {
		t.Fatal(err)
	}
	if got := activity(); got.State != "Cancelled" || got.Agent.Note != "" || got.Agent.Version <= task.Version {
		t.Fatal(got, got.Agent)
	}
}

func TestActivityJobAndTaskProgress(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	runner := watchedStub{
		done: make(chan json.RawMessage, 1),
		RunnerFunc: func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
			if tc.Call.Tool.Name != "exec_command" || !tc.AllowBackground {
				return nil, core.ErrDenied
			}
			return json.RawMessage(`{"job_id":"build","state":"Running","process_ref":"private-generation"}`), nil
		},
	}
	e, task := hostToolTask(t, Config{Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
	owner, err := read[taskRow](ctx, e, "tasks", task)
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Get(ctx, owner.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	work, err := e.Tasks().Create(ctx, TaskSpec{ParentID: task, Goal: "Run tests"})
	if err != nil {
		t.Fatal(err)
	}
	launch, err := e.Tools().Call(ctx, task, resourceCall("exec_command", map[string]any{"argv": []string{"build"}, "background": true}))
	if err != nil || launch.State != "Succeeded" {
		t.Fatal(err, launch)
	}
	runs := []string{"", owner.RunID, "unknown", owner.RunID}
	rows, err := s.SessionActivity(ctx, runs)
	if err != nil || len(rows) != 2 {
		t.Fatal(err, rows)
	}
	if a := rows[0]; a.ID != work.ID || a.Kind != "task" || a.State != "Running" || a.Summary != work.Goal {
		t.Fatal(a)
	}
	if a := rows[1]; a.ID != launch.CallID || a.Kind != "tool" || a.Name != "exec_command" || a.State != "Running" || a.JobID != "build" || a.ExitCode != nil || len(a.Args) == 0 || len(a.Result) == 0 {
		t.Fatal(a)
	}
	if strings.Contains(string(raw(rows)), "private-generation") {
		t.Fatal("leaked runner handle")
	}
	other := mustCreate(t, e, SessionConfig{Scope: s.Scope})
	if leaked, err := other.SessionActivity(ctx, runs); err != nil || len(leaked) != 0 {
		t.Fatal("cross-session activity", leaked, err)
	}
	_, err = e.FinishTask(ctx, TaskCompletion{TaskID: work.ID, State: "Failed", Note: "failed build", Evidence: []string{"build log"}}, Expect(work.Version))
	if err != nil {
		t.Fatal(err)
	}
	runner.done <- json.RawMessage(`{"job_id":"build","state":"Exited","exit_code":17,"process_ref":"private-generation","checkpoint_error":"checkpoint_failed"}`)
	final, err := waitUntil(ctx, e, func() ([]Activity, bool, error) {
		list, err := s.SessionActivity(ctx, runs)
		return list, len(list) == 2 && list[1].State == "Exited", err
	})
	if err != nil || len(final) != 2 || final[0].State != "Failed" || final[1].ID != launch.CallID || !final[1].CheckpointFailed || number(final[1].ExitCode) != 17 || strings.Contains(string(raw(final)), "private-generation") {
		t.Fatal(err, final)
	}
}

func TestActivityReplaysFailedRunAndPublicSummary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var dispatches atomic.Int32
	cfg := Config{DataDir: t.TempDir(), Mode: core.ReadOnly, Toolset: toolset.ReadOnly(),
		Runner: core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
			dispatches.Add(1)
			return nil, errors.New("private runner diagnostic")
		}),
		Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "tool" {
				return core.Reply{}, core.ErrInvalid
			}
			if last.Text == "other" {
				return core.Reply{Text: "ok", ReasoningSummary: "other summary"}, nil
			}
			return core.Reply{ReasoningSummary: "public summary", Calls: []core.ProposedCall{callForTest("lookup", "read_file", `{"path":"missing.txt"}`)}}, nil
		}),
	}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "same-workspace"})
	first, err := s.Send(ctx, "fail")
	if err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, first.ID); err != nil || result.State != "Failed" {
		t.Fatal(err, result)
	}
	other := mustCreate(t, e, SessionConfig{Scope: s.Scope})
	foreign, err := other.Chat(ctx, "other")
	if err != nil || foreign.Text != "ok" {
		t.Fatal(err, foreign)
	}
	next, err := s.Chat(ctx, "other")
	if err != nil || next.Text != "ok" {
		t.Fatal(err, next)
	}
	runs := []string{next.RunID, foreign.RunID, first.ID, first.ID}
	before, err := s.SessionActivity(ctx, runs)
	if err != nil || len(before) != 3 || before[0].RunID != next.RunID || before[0].Summary != "other summary" {
		t.Fatal(err, before)
	}
	if a := before[1]; a.Kind != "summary" || a.Summary != "public summary" || a.TurnID == "" || a.RunID != first.ID || a.TaskID != first.TaskID {
		t.Fatal(a)
	}
	if a := before[2]; a.Kind != "tool" || a.Name != "read_file" || a.State != "Failed" || a.Error == "" || a.RunID != first.ID || !strings.Contains(string(a.Args), "missing.txt") {
		t.Fatal(a)
	}
	if strings.Contains(string(raw(before)), "private runner diagnostic") {
		t.Fatal("private error exposed")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	reopened, err := e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	// This temporary store's JSONL is deliberately offline. The activity
	// projection must read indexes only, even for successfully completed runs.
	path := transcriptPath(t, e, s.ID)
	if err := os.Rename(path, path+".offline"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Rename(path+".offline", path); err != nil {
			t.Error(err)
		}
	}()
	if _, err := e.Runs().Result(ctx, next.RunID); err == nil {
		t.Fatal("expected unavailable transcript")
	}
	after, err := reopened.SessionActivity(ctx, runs)
	if err != nil || !reflect.DeepEqual(before, after) || dispatches.Load() != 1 {
		t.Fatal("replay changed activity or repeated tool execution", after, err, dispatches.Load())
	}
}

func TestActivityDetailBudget(t *testing.T) {
	for _, storage := range []string{"local", "memory"} {
		t.Run(storage, func(t *testing.T) {
			ctx := t.Context()
			cfg := Config{Model: answerModel("ok")}
			if storage == "local" {
				cfg.DataDir = t.TempDir()
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{Scope: "project"})
			const count = 22
			var ids []string
			err := e.update(ctx, func(tx Transaction) error {
				for i := range count {
					id := fmt.Sprint(i)
					ids = append(ids, id)
					r := runRow{Run: Run{ID: id, TaskID: "task" + id, SessionID: s.ID, State: "Succeeded", Version: 1}, ModelID: s.ModelID}
					c := callRow{RunID: id, TaskID: r.TaskID, TurnID: "turn" + id, Call: resourceCall("exec_command", map[string]any{"argv": []string{"build"}})}
					size := 124 << 10
					if i == count-1 {
						size = activityCallLimit + 1
					}
					c.Result = core.ToolResult{CallID: "call" + id, State: "Succeeded", Data: raw(map[string]any{"stdout": strings.Repeat("z", size), "exit_code": i, "checkpoint_skipped": i, "checkpoint_disabled": i == 0})}
					if err := put(tx, "tool_calls", c.Result.CallID, c); err != nil {
						return err
					}
					if err := put(tx, "runs", r.ID, r); err != nil {
						return err
					}
					if err := emit(tx, &r, Event{Kind: "tool.finished", TaskID: r.TaskID, Data: raw(c.Result.CallID)}); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := s.SessionActivity(ctx, ids)
			if err != nil || len(rows) != count {
				t.Fatal(err, len(rows))
			}
			size := 0
			for i, a := range rows {
				if a.CheckpointSkipped != i || a.CheckpointDisabled != (i == 0) {
					t.Fatalf("missing checkpoint status at %d", i)
				}
				if a.Name != "exec_command" || a.ID != "call"+ids[i] || a.State != "Succeeded" || a.ExitCode == nil || *a.ExitCode != int64(i) || a.TurnID != "turn"+ids[i] {
					t.Fatalf("missing header at %d", i)
				}
				size += len(a.Args) + len(a.Result)
			}
			if size > activityDetailBudget || !rows[0].Truncated || rows[count-2].Truncated || !rows[count-1].Truncated || len(rows[count-1].Result) > 0 {
				t.Fatalf("bad budget %d", size)
			}
			old, err := s.SessionActivity(ctx, ids[:1])
			if err != nil || len(old) != 1 || old[0].Truncated || len(old[0].Result) == 0 {
				t.Fatal("older receipt unavailable on direct query", err)
			}
		})
	}
}
