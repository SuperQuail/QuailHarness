package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func isCompactionRequest(r core.Request) bool {
	return len(r.Instructions) == 1 && r.Instructions[0].ID == "core.compaction"
}

// overflowHistory has enough completed turns for PlanCompaction to fold the
// oldest one while leaving recent turns intact. Its size is far below the
// default soft threshold, so no ordinary automatic compaction is planned.
func overflowHistory() (core.History, core.Message, string) {
	big := strings.Repeat("甲", 2000)
	h := core.History{Messages: []core.Message{
		{ID: "u1", Role: "user", Text: big},
		{ID: "a1", Role: "assistant", Text: "first answer"},
		{ID: "u2", Role: "user", Text: "second question"},
		{ID: "a2", Role: "assistant", Text: "second answer"},
		{ID: "u3", Role: "user", Text: "third question"},
		{ID: "a3", Role: "assistant", Text: "third answer"},
	}}
	return h, core.Message{ID: "u4", Role: "user", Text: "current request"}, big
}

func TestContextOverflowForcesCompactionAndRetry(t *testing.T) {
	history, input, big := overflowHistory()
	var calls []string
	var requests [][]core.Message
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if isCompactionRequest(r) {
			calls = append(calls, "summary")
			if len(r.Tools) != 0 {
				t.Fatal("summary request carried tools")
			}
			return core.Reply{Text: "HANDOFF"}, nil
		}
		calls = append(calls, "model")
		requests = append(requests, r.Messages)
		if len(requests) == 1 {
			return core.Reply{}, fmt.Errorf("%w: provider says the request is too long", core.ErrContextOverflow)
		}
		return core.Reply{Text: "recovered"}, nil
	})
	result, err := core.RunTurn(t.Context(), model, history, input)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, " "); got != "model summary model" {
		t.Fatalf("calls = %q", got)
	}
	if result.Reply.Text != "recovered" {
		t.Fatal(result.Reply)
	}
	if len(result.Compactions) != 1 || result.Compaction == nil || len(result.History.Compactions) != 1 {
		t.Fatal(result.Compactions, result.Compaction, result.History.Compactions)
	}
	mark := *result.Compaction
	if mark.Count != 6 || mark.Through != 2 || mark.Summary != "HANDOFF" {
		t.Fatalf("compaction = %+v", mark)
	}
	if len(result.SummaryUsage) != 1 {
		t.Fatalf("summary usage = %+v", result.SummaryUsage)
	}
	if len(result.History.Messages) != 8 || result.History.Messages[0].Text != big ||
		result.History.Messages[6].Text != input.Text || result.History.Messages[7].Text != "recovered" {
		t.Fatalf("raw history = %d messages", len(result.History.Messages))
	}
	if len(requests) != 2 || len(requests[0]) != 7 || len(requests[1]) != 6 {
		t.Fatalf("request lengths = %d, %d", len(requests[0]), len(requests[1]))
	}
	retry := requests[1]
	if retry[len(retry)-1].Text != input.Text || retry[0].Role != "assistant" || !strings.Contains(retry[0].Text, "HANDOFF") {
		t.Fatalf("retry did not reuse the original input inside the handoff view: %+v", retry)
	}
	view, err := result.History.Context()
	if err != nil || len(view) != 7 || view[5].Text != input.Text || view[6].Text != "recovered" {
		t.Fatal(view, err)
	}
}

func TestOverflowRecoveryStatePersistsAcrossResume(t *testing.T) {
	history, input, _ := overflowHistory()
	var summaries, models int
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if isCompactionRequest(r) {
			summaries++
			return core.Reply{Text: "HANDOFF"}, nil
		}
		models++
		if models == 1 {
			return core.Reply{}, core.ErrContextOverflow
		}
		return core.Reply{Text: "recovered"}, nil
	})
	agent, err := core.NewAgent(core.AgentConfig{Model: model})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := core.BeginTurn(history, input)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("simulated restart")
	var saved core.Checkpoint
	_, err = agent.Resume(t.Context(), cp, func(next core.Checkpoint) error {
		if next.OverflowForced && !next.InFlight && next.OverflowRecoveries == 1 {
			saved = next
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || saved.OverflowForced == false || saved.OverflowRetry || saved.OverflowRecoveries != 1 || models != 1 || summaries != 0 {
		t.Fatalf("checkpoint = %+v, err = %v, models=%d summaries=%d", saved, err, models, summaries)
	}
	// The host persists every checkpoint field, including the recovery cap.
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	var restored core.Checkpoint
	if err = json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if !restored.OverflowForced || restored.OverflowRecoveries != 1 {
		t.Fatalf("restored checkpoint = %+v", restored)
	}
	result, err := agent.Resume(t.Context(), restored, nil)
	if err != nil || result.Reply.Text != "recovered" || models != 2 || summaries != 1 || len(result.Compactions) != 1 {
		t.Fatal(result, err, models, summaries)
	}
}

func TestContextOverflowRecoveryIsCapped(t *testing.T) {
	history, input, _ := overflowHistory()
	var summaries, models int
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if isCompactionRequest(r) {
			summaries++
			return core.Reply{Text: "HANDOFF"}, nil
		}
		models++
		return core.Reply{}, core.ErrContextOverflow
	})
	agent, err := core.NewAgent(core.AgentConfig{Model: model})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := core.BeginTurn(history, input)
	if err != nil {
		t.Fatal(err)
	}
	cp.OverflowRecoveries = core.MaxOverflowRecoveries
	_, err = agent.Resume(t.Context(), cp, nil)
	if !errors.Is(err, core.ErrContextOverflow) {
		t.Fatalf("err = %v", err)
	}
	if summaries != 0 || models != 1 {
		t.Fatalf("capped recovery still dispatched: summaries=%d models=%d", summaries, models)
	}
}

func TestRepeatedOverflowTerminatesAndClearsForcedState(t *testing.T) {
	history, input, _ := overflowHistory()
	var summaries, models int
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if isCompactionRequest(r) {
			summaries++
			return core.Reply{Text: "HANDOFF"}, nil
		}
		models++
		return core.Reply{}, core.ErrContextOverflow
	})
	agent, err := core.NewAgent(core.AgentConfig{Model: model})
	if err != nil {
		t.Fatal(err)
	}
	cp, err := core.BeginTurn(history, input)
	if err != nil {
		t.Fatal(err)
	}
	var saved core.Checkpoint
	_, err = agent.Resume(t.Context(), cp, func(next core.Checkpoint) error {
		saved = next
		return nil
	})
	if !errors.Is(err, core.ErrContextOverflow) {
		t.Fatalf("err = %v", err)
	}
	if models != 2 || summaries != 1 {
		t.Fatalf("unexpected retries: models=%d summaries=%d", models, summaries)
	}
	if saved.OverflowForced || saved.OverflowRetry {
		t.Fatalf("forced state was not cleared: %+v", saved)
	}
	// The exhausted counter survives the cleared flags, so another resume may
	// retry the request but cannot start another emergency compaction.
	if _, err = agent.Resume(t.Context(), saved, nil); !errors.Is(err, core.ErrContextOverflow) || models != 3 || summaries != 1 {
		t.Fatalf("resume after terminal overflow: %v models=%d summaries=%d", err, models, summaries)
	}
}

func TestAutomaticSummaryOverflowDoesNotRecurse(t *testing.T) {
	const window = 10000
	big := strings.Repeat("甲", 8500)
	history := core.History{Messages: []core.Message{
		{Role: "user", Text: big},
		{Role: "assistant", Text: "ok"},
	}}
	input := core.Message{Role: "user", Text: "next"}
	var summaries, models int
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if isCompactionRequest(r) {
			summaries++
			return core.Reply{}, fmt.Errorf("%w: summary request is too long", core.ErrContextOverflow)
		}
		models++
		return core.Reply{Text: "answered"}, nil
	})
	agent, err := core.NewAgent(core.AgentConfig{Model: model, ContextWindow: window})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.RunTurn(t.Context(), history, input)
	if err != nil || result.Reply.Text != "answered" {
		t.Fatal(result, err)
	}
	if summaries != 1 || models != 1 {
		t.Fatalf("summary overflow recursed: summaries=%d models=%d", summaries, models)
	}
	if result.Compaction != nil || len(result.History.Compactions) != 0 || len(result.SummaryUsage) != 1 {
		t.Fatal(result.Compaction, result.History.Compactions, result.SummaryUsage)
	}
}

func TestManualCompactionReturnsSummaryOverflow(t *testing.T) {
	history, _, _ := overflowHistory()
	var summaries int
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		summaries++
		return core.Reply{}, fmt.Errorf("%w", core.ErrContextOverflow)
	})
	if _, err := history.Compact(t.Context(), model, "manual"); !errors.Is(err, core.ErrContextOverflow) {
		t.Fatalf("err = %v", err)
	}
	if summaries != 1 {
		t.Fatalf("summaries = %d", summaries)
	}
}

func TestOverflowWithoutPriorHistoryIsTerminal(t *testing.T) {
	var calls int
	model := core.ModelFunc(func(_ context.Context, _ core.Request) (core.Reply, error) {
		calls++
		return core.Reply{}, core.ErrContextOverflow
	})
	if _, err := core.RunTurn(t.Context(), model, core.History{}, core.Message{Role: "user", Text: "first"}); !errors.Is(err, core.ErrContextOverflow) {
		t.Fatalf("err = %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}
