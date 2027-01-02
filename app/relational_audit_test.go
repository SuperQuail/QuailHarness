package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Exercise the real write/approval protocol. The executor only counts
// invocations so a replay during recovery is immediately visible.
func auditApprovalConfig(executions *atomic.Int32) Config {
	return Config{
		Mode:    core.WorkspaceWrite,
		Toolset: toolset.Editor(),
		Policy:  core.AuthorizeFunc(askForWriteForTest),
		Model: core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
			if r.Messages[len(r.Messages)-1].Role == "tool" {
				return core.Reply{Text: "confirmed"}, nil
			}
			return core.Reply{Calls: []core.ProposedCall{callForTest("save", "write_file", `{"path":"review.txt","content":"review"}`)}}, nil
		}),
		Runner: core.RunnerFunc(func(_ context.Context, _ core.ToolContext) (json.RawMessage, error) {
			executions.Add(1)
			return raw("saved"), nil
		}),
	}
}

func TestInjectedStoreRejectsMissingLease(t *testing.T) {
	ctx := integrationContext(t)
	backend := NewMemoryStore().(*recordStore)
	var calls atomic.Int32
	cfg := auditApprovalConfig(&calls)
	cfg.Store = backend
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "shared"})
	pending, err := s.Chat(ctx, "save")
	if err != nil || pending.ApprovalID == "" {
		t.Fatal(pending, err)
	}
	ap, err := e.Approvals().Get(ctx, pending.ApprovalID)
	if err != nil || calls.Load() != 0 {
		t.Fatal(ap, err, calls.Load())
	}
	lease, err := e.Lease(ctx, ap.TaskID)
	if err != nil || lease.Epoch != 1 || lease.RevokedAt != nil {
		t.Fatal(lease, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	// Losing an existing lease must not silently re-authorize a task.
	stored := backend.memory["leases"][lease.ID]
	delete(backend.memory["leases"], lease.ID)
	if engine, err := Open(ctx, cfg); !errors.Is(err, core.ErrNotFound) {
		if engine != nil {
			engine.Close()
		}
		t.Fatalf("re-issued missing lease: %v", err)
	}
	backend.memory["leases"][lease.ID] = stored
	e = mustOpen(t, cfg)
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(ap.Version)); err != nil {
		t.Fatal(err)
	}
	if done, err := e.Runs().Wait(ctx, pending.RunID); err != nil || done.State != "Succeeded" || calls.Load() != 1 {
		t.Fatal(done, err, calls.Load())
	}
}

func TestSQLiteApprovalMemoryAndModelCatalogAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	var calls atomic.Int32
	cfg := auditApprovalConfig(&calls)
	cfg.DataDir = t.TempDir()
	e := mustOpen(t, cfg)
	p, err := e.Models().SaveProvider(ctx, Provider{Name: "saved", Protocol: "mock", Endpoint: "local", CredentialRef: "vault/saved"})
	if err != nil {
		t.Fatal(err)
	}
	model, err := e.Models().Save(ctx, core.ModelInfo{ProviderID: p.ID, RemoteID: "demo", Version: "v1", Capabilities: []string{"chat"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Models().Bind(ctx, Binding{Scope: "catalog", Purpose: "chat", ModelID: model.ID}); err != nil {
		t.Fatal(err)
	}
	memory, err := e.Memory().Save(ctx, Memory{Text: "persist this note", Scope: "shared", Source: "source/1"}, Key("save-note"))
	if err != nil {
		t.Fatal(err)
	}
	s := mustCreate(t, e, SessionConfig{Scope: "shared"})
	pending, err := s.Chat(ctx, "save")
	if err != nil || pending.ApprovalID == "" {
		t.Fatal(pending, err)
	}
	expected, err := e.Approvals().Get(ctx, pending.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	if scalar(t, db, "SELECT COUNT(*) FROM quail_records WHERE bucket='grants'") != 0 {
		t.Fatal("premature grant before approval")
	}
	db.Close()

	e = mustOpen(t, cfg)
	ap, err := e.Approvals().Get(ctx, expected.ID)
	if err != nil || ap.CallID != expected.CallID || ap.TargetHash != expected.TargetHash || ap.Version != expected.Version || !slices.Equal(ap.Paths, expected.Paths) {
		t.Fatalf("lost approval: %+v, %v", ap, err)
	}
	if result, err := e.Tools().Result(ctx, ap.CallID); err != nil || result.State != "Pending" || calls.Load() != 0 {
		t.Fatal(result, err, calls.Load())
	}
	if list, err := e.Memory().Search(ctx, memory.Scope, "persist"); err != nil || len(list) != 1 || list[0] != memory {
		t.Fatal(list, err)
	}
	if list, err := e.Memory().Search(ctx, "other", "persist"); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if got, err := e.Models().Get(ctx, model.ID); err != nil || got.ProviderID != p.ID || got.Version != model.Version || !slices.Equal(got.Capabilities, model.Capabilities) {
		t.Fatal(got, err)
	}
	if got, err := read[Provider](ctx, e, "providers", p.ID); err != nil || got != p {
		t.Fatal(got, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: expected.ID, Choice: core.AllowOnce}, Expect(expected.Version)); err != nil {
		t.Fatal(err)
	}
	if done, err := e.Runs().Wait(ctx, pending.RunID); err != nil || done.State != "Succeeded" || calls.Load() != 1 {
		t.Fatal(done, err, calls.Load())
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	// Without an injected default, creating a session must use the stored binding.
	e = mustOpen(t, Config{DataDir: cfg.DataDir})
	if bound := mustCreate(t, e, SessionConfig{Scope: "catalog"}); bound.ModelID != model.ID {
		t.Fatal(bound.ModelID)
	}
	if result, err := e.Tools().Result(ctx, expected.CallID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
}

func TestSQLitePurgeApprovedEffects(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	var calls atomic.Int32
	cfg := auditApprovalConfig(&calls)
	cfg.DataDir = t.TempDir()
	e := mustOpen(t, cfg)
	memory, err := e.Memory().Save(ctx, Memory{Text: "keep me", Scope: "shared", Source: "host"}, Key("independent"))
	if err != nil {
		t.Fatal(err)
	}
	s := mustCreate(t, e, SessionConfig{Scope: memory.Scope})
	run, err := s.Chat(ctx, "write", Key("delete-run"))
	if err != nil || run.ApprovalID == "" {
		t.Fatal(run, err)
	}
	approve := Resolution{ApprovalID: run.ApprovalID, Choice: core.AllowOnce}
	receipt, err := e.Approvals().Resolve(ctx, approve, Expect(1), Key("delete-approve"))
	if err != nil || receipt.CallID == "" {
		t.Fatal(receipt, err)
	}
	if done, err := e.Runs().Wait(ctx, run.RunID); err != nil || done.State != "Succeeded" || calls.Load() != 1 {
		t.Fatal(done, err, calls.Load())
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	if replay, err := e.Approvals().Resolve(ctx, approve, Expect(1), Key("delete-approve")); err != nil || replay != receipt || calls.Load() != 1 {
		t.Fatal(replay, err, calls.Load())
	}
	if got, err := e.Tools().Result(ctx, receipt.CallID); err != nil || got.State != "Succeeded" || got.ActionID != receipt.ActionID || string(got.Data) != `"saved"` {
		t.Fatal(got, err)
	}
	current, err := e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Sessions().Delete(ctx, s.ID, Expect(current.Version)); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	for _, tbl := range []string{"quail_sessions", "quail_messages", "quail_runs", "quail_events", "quail_usage_records"} {
		if n := scalar(t, db, "SELECT COUNT(*) FROM "+tbl); n != 0 {
			t.Errorf("retained %s: %d", tbl, n)
		}
	}
	for _, bucket := range []string{"tasks", "attempts", "leases", "tool_calls", "approvals", "grants"} {
		if n := scalar(t, db, "SELECT COUNT(*) FROM quail_records WHERE bucket=?", bucket); n != 0 {
			t.Errorf("retained bucket %s: %d", bucket, n)
		}
	}
	if scalar(t, db, "SELECT COUNT(*) FROM quail_records WHERE bucket='memory'") != 1 {
		t.Fatal("lost host memory")
	}
	db.Close()

	e = mustOpen(t, cfg)
	if _, err := e.Tools().Result(ctx, receipt.CallID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := e.Approvals().Get(ctx, run.ApprovalID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := e.Runs().ByKey(ctx, "delete-run"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := read[operation](ctx, e, "requests", "delete-approve"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if list, err := e.Memory().Search(ctx, memory.Scope, "keep"); err != nil || len(list) != 1 || list[0] != memory {
		t.Fatal(list, err)
	}
	if calls.Load() != 1 {
		t.Fatal("side effect replayed")
	}
}
