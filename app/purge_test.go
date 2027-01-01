package app

import (
	"errors"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestDeleteSessionRemovesOwnedRecordsAndPreservesFork(t *testing.T) {
	ctx := t.Context()
	// This deliberately inserts orphaned records to exercise cleanup of
	// partially populated custom stores. Ent rejects orphan rows at commit.
	e, task := resourceEngine(t, Config{})
	s, err := e.Sessions().Create(ctx, SessionConfig{ID: task.SessionID, ModelID: "mock/demo", Scope: task.Scope}, Key("create"))
	if err != nil {
		t.Fatal(err)
	}
	shared, err := e.Publish(ctx, task.ID, "image.png", []byte("shared"))
	if err != nil {
		t.Fatal(err)
	}
	private, err := e.Publish(ctx, task.ID, "answer.md", []byte("private"))
	if err != nil {
		t.Fatal(err)
	}
	host, err := e.Memory().Save(ctx, Memory{Scope: s.Scope, Text: "outside", Source: "external"}, Key("host"))
	if err != nil {
		t.Fatal(err)
	}
	msg := core.Message{Text: "keep", Parts: []core.Part{{Kind: "image", Ref: shared.Ref}}}
	markMessage(&msg, s.ID, 1, 1)
	snapshot, err := (core.History{Messages: []core.Message{msg}}).WithSummary("head", 1, "test summary")
	if err != nil {
		t.Fatal(err)
	}
	head := historyBoundary{Compaction: snapshot.Compactions[0]}
	r := runRow{Run: Run{ID: "r", TaskID: task.ID, SessionID: s.ID, State: "Succeeded"}}
	task.RunID = r.ID
	task.State = "Succeeded"
	records := []struct {
		bucket, key string
		value       any
	}{
		{"messages", s.ID, []core.Message{msg}},
		{"tasks", task.ID, task},
		{"tasks", "sub", taskRow{Task: Task{ID: "sub", RunID: r.ID, ParentID: task.ID}}},
		{"attempts", "attempt", Attempt{TaskID: "sub"}},
		{"frames", "sub", executionFrame{}},
		{"instances", "child", childRow{Child: Child{TaskID: "sub"}, RunID: r.ID}},
		{"transfers", "handoff", transferRow{Transfer: Transfer{TaskID: task.ID}}},
		{"tool_calls", "call", callRow{TaskID: "sub", RunID: r.ID}},
		{"approvals", "approval", approvalRow{Approval: Approval{TaskID: "sub"}}},
		{"acks", r.ID, 2},
		{"checkpoints", "cp", Checkpoint{TaskID: task.ID}},
		{"context_snapshots", "turn", ContextReport{TurnID: "turn"}},
		{"context_heads", s.ID, head},
		{"context_points:" + s.ID, "head", head},
		{"context_points:" + s.ID, "point", historyBoundary{}},
		{"memory", "local", memoryRow{Memory: Memory{ID: "local", Text: "private"}, SessionID: s.ID}},
		{"requests", "send", operation{Kind: "run.send", Value: raw(r.Run)}},
		{"requests", "agent", operation{Kind: "agent.spawn", Value: raw(Child{ID: "child"})}},
		{"requests", "call", operation{Kind: "tool.call", Value: raw("call")}},
		{"requests", "message", operation{Kind: "agent.send", Value: raw(Receipt{ID: "m1"})}},
		{"requests", "memory", operation{Kind: "memory.save", Value: raw("local")}},
	}
	if err := e.update(ctx, func(tx Transaction) error {
		for _, v := range records {
			if err := put(tx, v.bucket, v.key, v.value); err != nil {
				return err
			}
		}
		if err := emit(tx, &r, Event{Kind: "model.started", TurnID: "turn"}); err != nil {
			return err
		}
		if err := emit(tx, &r, Event{Kind: "agent.message", Data: raw(core.Message{ID: "m1"})}); err != nil {
			return err
		}
		return put(tx, "requests", "global", operation{Kind: "models.save", Value: raw(core.ModelInfo{ID: s.ID})})
	}); err != nil {
		t.Fatal(err)
	}
	branch, err := s.Fork(ctx, msg.ForkPoint, Key("branch"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(s.Version), Key("delete")); err != nil {
		t.Fatal(err)
	}
	if err := e.store.View(ctx, func(reader Reader) error {
		for _, v := range records {
			if _, err := reader.Get(v.bucket, v.key); !errors.Is(err, core.ErrNotFound) {
				t.Errorf("retained %s[%q]: %v", v.bucket, v.key, err)
			}
		}
		for bucket, key := range map[string]string{"sessions": s.ID, "runs": r.ID, "requests": "create", "artifacts": private.ID, "artifact_data": private.ID} {
			if _, err := reader.Get(bucket, key); !errors.Is(err, core.ErrNotFound) {
				t.Errorf("retained %s[%q]: %v", bucket, key, err)
			}
		}
		if events, err := reader.List("events:" + r.ID); err != nil || len(events) != 0 {
			t.Errorf("retained events: %v %v", events, err)
		}
		for _, key := range []string{"global", "host", "branch", "delete"} {
			if _, err := reader.Get("requests", key); err != nil {
				t.Errorf("lost unrelated receipt %q: %v", key, err)
			}
		}
		return validateArtifact(reader, shared.Ref, branch.Scope, branch.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := branch.Messages(ctx, Page{}); err != nil || len(got.Items) != 1 || got.Items[0].Text != "keep" {
		t.Fatalf("fork history: %+v %v", got, err)
	}
	if got, err := e.Memory().Search(ctx, s.Scope, ""); err != nil || len(got) != 1 || got[0] != host {
		t.Fatalf("host memory: %+v %v", got, err)
	}
	if _, err := e.Sessions().Delete(ctx, branch.ID, Expect(branch.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Artifacts().Read(ctx, shared.Ref); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("retained unreferenced bytes: %v", err)
	}
}
