package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func appStepRegistry(t *testing.T, run func(context.Context, int) (json.RawMessage, error)) *core.ToolRegistry {
	t.Helper()
	reg := core.NewToolRegistry()
	def := core.ToolDef{
		Ref:         core.ToolRef{Name: "tick", Version: "1"},
		Description: "Record one counted tick.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}},"additionalProperties":false}`),
	}
	if err := reg.Register(def, func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var in struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, err
		}
		return run(ctx, in.N)
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func appStepToolCount(req core.Request) int {
	n := 0
	for _, m := range req.Messages {
		if m.Role == "tool" {
			n++
		}
	}
	return n
}

func TestAppDefaultMaxStepsBeyond32(t *testing.T) {
	const rounds = 40
	ctx := integrationContext(t)
	var toolRuns, modelCalls atomic.Int32
	reg := appStepRegistry(t, func(_ context.Context, n int) (json.RawMessage, error) {
		call := int(toolRuns.Add(1))
		if n != call {
			return nil, fmt.Errorf("tick %d executed at position %d", n, call)
		}
		return json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)), nil
	})
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		modelCalls.Add(1)
		done := appStepToolCount(req)
		if done >= rounds {
			return core.Reply{Text: fmt.Sprintf("done after %d rounds", done)}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{callForTest(
			fmt.Sprintf("tick-%d", done+1), "tick", fmt.Sprintf(`{"n":%d}`, done+1),
		)}}, nil
	})
	e := mustOpen(t, Config{Model: model, Tools: reg})
	if e.cfg.MaxSteps != 0 {
		t.Fatalf("default engine MaxSteps = %d, want 0", e.cfg.MaxSteps)
	}
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(ctx, "run forty rounds")
	if err != nil || r.State != "Succeeded" || r.Text != "done after 40 rounds" ||
		modelCalls.Load() != rounds+1 || toolRuns.Load() != rounds {
		t.Fatalf("result=%+v err=%v modelCalls=%d toolRuns=%d", r, err, modelCalls.Load(), toolRuns.Load())
	}
	tasks, err := e.Tasks().List(ctx, r.RunID)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks=%+v err=%v", tasks, err)
	}
	row, err := read[taskRow](ctx, e, "tasks", tasks[0].ID)
	if err != nil || row.MaxSteps != 0 {
		t.Fatalf("persisted root MaxSteps=%d err=%v", row.MaxSteps, err)
	}
}

func TestAppUnlimitedCancellationStopsRun(t *testing.T) {
	ctx := integrationContext(t)
	reached := make(chan struct{})
	var steps atomic.Int32
	reg := appStepRegistry(t, func(toolCtx context.Context, _ int) (json.RawMessage, error) {
		if steps.Add(1) == 33 {
			close(reached)
			<-toolCtx.Done()
			return nil, toolCtx.Err()
		}
		return json.RawMessage(`{}`), nil
	})
	model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Calls: []core.ProposedCall{callForTest(fmt.Sprint(steps.Load()+1), "tick", "{}")}}, nil
	})
	e := mustOpen(t, Config{Model: model, Tools: reg})
	run, err := mustCreate(t, e, SessionConfig{}).Send(ctx, "cancel a long run")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-reached:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	status, err := e.Runs().Status(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Cancel(ctx, run.ID, "stop", Expect(status.Version)); err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Cancelled" || steps.Load() != 33 {
		t.Fatal(result, err, steps.Load())
	}
}

func TestChildExplicitMaxStepsWithUnlimitedParent(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	var childCalls atomic.Int32
	reg := appStepRegistry(t, func(_ context.Context, n int) (json.RawMessage, error) {
		return json.RawMessage(fmt.Sprintf(`{"n":%d}`, n)), nil
	})
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if !isChildRequest(req) {
			return calls.generate(ctx, req)
		}
		done := appStepToolCount(req)
		if strings.HasPrefix(req.Messages[0].Text, "limited") {
			childCalls.Add(1)
			return core.Reply{Calls: []core.ProposedCall{callForTest(
				fmt.Sprintf("child-%d", done+1), "tick", "{}",
			)}}, nil
		}
		return core.Reply{Text: "unlimited child ok"}, nil
	})
	e := mustOpen(t, Config{
		Model: model, Tools: reg, Toolset: toolset.Only("agent_spawn"),
	})
	run, parent := startAgentRun(t, ctx, e, calls)

	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "limited child", MaxSteps: 3})
	if err != nil {
		t.Fatal(err)
	}
	row, err := read[taskRow](ctx, e, "tasks", child.TaskID)
	if err != nil || row.MaxSteps != 3 {
		t.Fatalf("child MaxSteps=%d err=%v", row.MaxSteps, err)
	}
	results, err := e.Agents().WaitAll(ctx, []string{child.ID})
	if err != nil || len(results) != 1 || results[0].State != "Failed" ||
		results[0].Reason != "step_limit" || !slices.Contains(results[0].Report.Blockers, "step_limit") ||
		!strings.Contains(results[0].Next, "maximum model steps") || childCalls.Load() != 3 {
		t.Fatalf("child result=%+v err=%v modelCalls=%d", results, err, childCalls.Load())
	}

	unlimitedChild, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "unlimited child"})
	if err != nil {
		t.Fatal(err)
	}
	row, err = read[taskRow](ctx, e, "tasks", unlimitedChild.TaskID)
	if err != nil || row.MaxSteps != 0 {
		t.Fatalf("unlimited child MaxSteps=%d err=%v", row.MaxSteps, err)
	}
	unlimitedResults, err := e.Agents().WaitAll(ctx, []string{unlimitedChild.ID})
	if err != nil || len(unlimitedResults) != 1 || unlimitedResults[0].State != "Succeeded" {
		t.Fatalf("unlimited child result=%+v err=%v", unlimitedResults, err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "unlimited child ok", "Partial")
}
