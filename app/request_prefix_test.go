package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

func TestRequestPrefixComparison(t *testing.T) {
	req := core.Request{
		Instructions: []prompt.Block{{Content: "system"}},
		Tools: []core.ToolDef{
			{Ref: core.ToolRef{Name: "a"}, Schema: json.RawMessage(`{"type":"object"}`)},
			{Ref: core.ToolRef{Name: "b"}, Schema: json.RawMessage(`{}`)},
		},
		Messages: []core.Message{{Role: "user", Text: "a"}, {Role: "assistant", Text: "b"}, {Role: "user", Text: "c"}},
	}
	var f executionFrame
	var first ContextReport
	recordRequestPrefix(&first, &f, req, 81)
	if p := first.Prefix; p == nil || p.Reason != "first" || p.PreviousMessages != 0 || p.Messages != 3 || p.EstimatedInputTokens != 81 {
		t.Fatalf("first = %+v", p)
	}
	for _, tc := range []struct {
		name, reason string
		common       int
		change       func(*core.Request)
	}{
		{"append", "append", 3, func(r *core.Request) { r.Messages = append(r.Messages, core.Message{Role: "assistant", Text: "d"}) }},
		{"edit", "history_changed", 1, func(r *core.Request) { r.Messages[1].Text = "z" }},
		{"shorter", "history_changed", 2, func(r *core.Request) { r.Messages = r.Messages[:2] }},
		{"metadata", "unchanged", 3, func(r *core.Request) { r.Messages[0].ID = "stored" }},
		{"system", "instructions_changed", 3, func(r *core.Request) { r.Instructions[0].Content = "edited" }},
		{"schema", "tools_changed", 3, func(r *core.Request) { r.Tools[0].Schema = json.RawMessage(`{"type":"array"}`) }},
		{"order", "tools_changed", 3, func(r *core.Request) { r.Tools[0], r.Tools[1] = r.Tools[1], r.Tools[0] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, r := f, core.CloneRequest(req)
			tc.change(&r)
			var snap ContextReport
			recordRequestPrefix(&snap, &next, r, 82)
			p := snap.Prefix
			if p == nil || p.Reason != tc.reason || p.CommonMessages != tc.common || p.PreviousMessages != 3 ||
				(p.InstructionsHash != first.Prefix.InstructionsHash) != (tc.reason == "instructions_changed") ||
				(p.ToolsHash != first.Prefix.ToolsHash) != (tc.reason == "tools_changed") {
				t.Fatalf("comparison = %+v", p)
			}
		})
	}
}

func TestRequestPrefixPrivateAndReadOnly(t *testing.T) {
	m := core.Message{Role: "assistant", Text: "private-body", Parts: []core.Part{{Kind: "tool_call", Text: `{"x":"private-argument"}`}}}
	replay := core.ChatReplay{Owner: "private-owner", Digest: digest(raw(m)), ReasoningContent: "private-thinking"}
	m = m.WithChatReplay(replay)
	reply := core.Reply{Calls: []core.ProposedCall{{CallID: "call"}}}.WithResponseReasoning(core.Request{}, replay.Owner,
		[]core.ResponseReasoning{{EncryptedContent: "private-signature"}})
	req := core.Request{
		Instructions: []prompt.Block{{Content: "private-key"}},
		Tools:        []core.ToolDef{{Description: "private-description", Schema: json.RawMessage(`{"title":"private-schema"}`)}},
		Messages:     []core.Message{m},
	}.WithProtocol(reply.ProtocolState())
	before := core.CloneRequest(req)
	f := executionFrame{Protocol: reply.ProtocolState()}
	snap := ContextReport{Hash: "base"}
	recordRequestPrefix(&snap, &f, req, 10)
	finalizeSnapshot(&snap, req.Messages)
	if !reflect.DeepEqual(before, req) || snap.Hash != digest(raw([]any{"base", before.Messages})) || !snap.Prefix.LocalOnly {
		t.Fatal("request, hash or private continuation handling changed")
	}
	if bytes.Contains(raw([]any{snap, f.Prefix}), []byte("private-")) || bytes.Contains(raw(snap), []byte(f.Prefix.MessageHashes[0])) {
		t.Fatal("diagnostics persisted private content or snapshot persisted individual message hashes")
	}
}

func TestRequestPrefixCompactionAndRollback(t *testing.T) {
	req := core.Request{Messages: []core.Message{{Role: "user", Text: "start"}}}
	var f executionFrame
	recordRequestPrefix(&ContextReport{}, &f, req, 20)
	baseline := raw(f.Prefix)
	for _, summary := range []executionFrame{{Summary: &core.CompactionPlan{}}, {TurnSummary: &core.TurnCompactionPlan{}}} {
		summary.Prefix = f.Prefix
		var snap ContextReport
		recordRequestPrefix(&snap, &summary, core.Request{}, 10)
		summary.skipAutomaticSummary()
		if snap.Prefix != nil || !bytes.Equal(raw(summary.Prefix), baseline) {
			t.Fatal("failed summary affected ordinary request comparison")
		}
	}
	next := f
	markPrefixCompaction(&next)
	if !bytes.Equal(raw(f.Prefix), baseline) {
		t.Fatal("uncommitted installation mutated the original frame")
	}
	var restored executionFrame
	if err := json.Unmarshal(raw(next), &restored); err != nil {
		t.Fatal(err)
	}
	restored.Compacted = true
	// A failed dispatch has its own snapshot, but never commits the candidate.
	prior := restored.Prefix
	saved := raw(prior)
	staged := executionFrame{Prefix: prior}
	var failed ContextReport
	recordRequestPrefix(&failed, &staged, core.Request{}, 10)
	if failed.Prefix.Reason != "compacted" || staged.Prefix == prior || staged.Prefix.Compacted || !bytes.Equal(saved, raw(prior)) {
		t.Fatal("a failed attempt consumed the previous compaction mark or baseline")
	}
	for _, reason := range []string{"compacted", "append"} {
		req.Messages = append(req.Messages, core.Message{Role: "user", Text: reason})
		var snap ContextReport
		recordRequestPrefix(&snap, &restored, req, 30)
		if p := snap.Prefix; p.Reason != reason || p.CommonMessages != len(req.Messages)-1 {
			t.Fatalf("after install = %+v", p)
		}
	}
}

func TestRequestPrefixAdmittedDispatch(t *testing.T) {
	ctx := integrationContext(t)
	tools := core.NewToolRegistry()
	def := core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Lookup", Schema: json.RawMessage(`{"type":"object"}`)}
	if err := tools.Register(def, func(context.Context, json.RawMessage) (json.RawMessage, error) { return raw("receipt"), nil }); err != nil {
		t.Fatal(err)
	}
	var expected []byte
	model := costTestModel{estimate: func(_ context.Context, req core.Request) (core.Usage, error) {
		// Root preview sets this existing flag in generateWithPreview after admission.
		req.IncludeReasoningSummary = true
		expected = raw(req)
		return costUsage(99, 2, 7), nil
	}}
	model.ModelFunc = func(_ context.Context, req core.Request) (core.Reply, error) {
		if !bytes.Equal(expected, raw(req)) {
			return core.Reply{}, errors.New("admission changed the request sent to the model")
		}
		u := costUsage(30, 2, 7)
		read := int64(11)
		u.CacheReadTokens = &read
		if len(req.Messages) == 1 {
			return core.Reply{Calls: []core.ProposedCall{callForTest("call", "lookup", "{}")}, Usage: u}, nil
		}
		if req.Messages[0].Text == "fail" {
			return core.Reply{Usage: u}, errors.New("failed second dispatch")
		}
		return core.Reply{Text: "done", Usage: u}, nil
	}
	store := newRestartStore()
	e := mustOpen(t, Config{Store: store, Model: model, Tools: tools})
	for _, input := range []string{"ask", "fail"} {
		s := mustCreate(t, e, SessionConfig{Budget: Budget{Tokens: 1000}})
		r, err := s.Chat(ctx, input)
		if err != nil || (input == "ask" && r.Text != "done") || (input == "fail" && r.State != "Failed") || r.Usage.Calls != 2 || number(r.Usage.CostMicroUSD) != 14 {
			t.Fatalf("dispatch: %v, %s, %+v", err, r.Reason, r.Usage)
		}
		usage, err := e.UsageRecords(ctx, r.RunID, Page{})
		if err != nil || len(usage.Items) != 2 {
			t.Fatalf("usage records: %v, %d", err, len(usage.Items))
		}
		seen := map[string]int{}
		for _, u := range usage.Items {
			snap, err := e.Context().Snapshot(ctx, strings.TrimPrefix(u.ID, "usage/"))
			p := snap.Prefix
			if err != nil || p == nil || p.EstimatedInputTokens != 99 || number(u.InputTokens) != 30 || number(u.CacheReadTokens) != 11 || number(u.CostMicroUSD) != 7 {
				t.Fatalf("admission or usage: %v, %+v", err, p)
			}
			seen[p.Reason]++
			if p.Reason == "append" && (p.Messages != 3 || p.PreviousMessages != 1 || p.CommonMessages != 1) {
				t.Fatalf("tool append = %+v", p)
			}
		}
		if seen["first"] != 1 || seen["append"] != 1 {
			t.Fatalf("per-task comparisons = %v", seen)
		}
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	store.first(t, func(r Reader) bool {
		frames, err := rows[executionFrame](r, "frames")
		if err != nil || len(frames) != 1 || frames[0].Failure == "" {
			return false
		}
		p := frames[0].Prefix
		if p == nil || len(p.MessageHashes) != 1 {
			t.Fatal("failed model call replaced the last successful prefix")
		}
		return true
	})
}

func TestRequestPrefixSummaryDispatch(t *testing.T) {
	ctx := integrationContext(t)
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			return core.Reply{Text: "handoff", Usage: costUsage(12, 1, 0)}, nil
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: strings.Repeat("旧", 1700)}, nil
		}
		return core.Reply{Text: "done", Usage: costUsage(21, 1, 0)}, nil
	})
	e := mustOpen(t, Config{Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if r, err := s.Chat(ctx, "first"); err != nil || r.State != "Succeeded" {
		t.Fatal(err, r.Reason)
	}
	r, err := s.Chat(ctx, "next")
	if err != nil || r.Text != "done" || r.CompactionInfo == nil || r.Usage.Calls < 2 {
		t.Fatal(err, r.Reason, r.Usage.Calls)
	}
	usage, err := e.UsageRecords(ctx, r.RunID, Page{})
	if err != nil || int64(len(usage.Items)) != r.Usage.Calls {
		t.Fatal(err, len(usage.Items))
	}
	for _, u := range usage.Items {
		snap, err := e.Context().Snapshot(ctx, strings.TrimPrefix(u.ID, "usage/"))
		if err != nil || (snap.Prefix == nil) != (number(u.InputTokens) == 12) ||
			snap.Prefix != nil && (snap.Prefix.Reason != "compacted" || snap.Prefix.PreviousMessages != 0) {
			t.Fatalf("summary leaked into the next task's baseline: %v, %+v", err, snap.Prefix)
		}
	}
}

func TestRequestPrefixCheckpoint(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{})
	task := taskRow{Task: Task{ID: "task", RunID: "run", State: "Running"}}
	f := executionFrame{TurnID: "turn", Steps: 2}
	if err := e.update(ctx, func(tx Transaction) error {
		if err := put(tx, "runs", task.RunID, runRow{Run: Run{ID: task.RunID, TaskID: task.ID}}); err != nil {
			return err
		}
		if err := put(tx, "tasks", task.ID, task); err != nil {
			return err
		}
		return put(tx, "frames", task.ID, f)
	}); err != nil {
		t.Fatal(err)
	}
	cp, err := e.Context().Checkpoint(ctx, task.ID)
	if err != nil || cp.Digest != digest(raw([]any{task.ID, task.ModelID, task.Attempt, f})) || bytes.Contains(raw(f), []byte(`"Prefix"`)) {
		t.Fatalf("baseline checkpoint = %+v, %v", cp, err)
	}
	recordRequestPrefix(&ContextReport{}, &f, core.Request{Messages: []core.Message{{Role: "user", Text: "a"}}}, 1)
	if err := e.saveFrame(ctx, task.ID, &f); err != nil {
		t.Fatal(err)
	}
	if again, err := e.Context().Checkpoint(ctx, task.ID); err != nil || cp != again {
		t.Fatalf("diagnostics changed checkpoint = %+v, %v", again, err)
	}
	rollback := errors.New("dispatch rolled back")
	err = e.update(ctx, func(tx Transaction) error {
		next := f
		var snap ContextReport
		recordRequestPrefix(&snap, &next, core.Request{Messages: []core.Message{{Role: "user", Text: "b"}}}, 1)
		if err := put(tx, "frames", task.ID, next); err != nil {
			return err
		}
		return rollback
	})
	stored, readErr := read[executionFrame](ctx, e, "frames", task.ID)
	if !errors.Is(err, rollback) || readErr != nil || !reflect.DeepEqual(stored.Prefix, f.Prefix) || stored.Prefix == nil {
		t.Fatalf("rollback changed the durable baseline: %v %v", err, readErr)
	}
	f.Steps++
	if err := e.saveFrame(ctx, task.ID, &f); err != nil {
		t.Fatal(err)
	}
	if next, err := e.Context().Checkpoint(ctx, task.ID); err != nil || next.Digest == cp.Digest {
		t.Fatal("business state missing from checkpoint", next, err)
	}
}
