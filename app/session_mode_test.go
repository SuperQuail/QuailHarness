package app

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func offersWrite(r core.Request) bool {
	return slices.ContainsFunc(r.Tools, func(d core.ToolDef) bool { return d.Ref.Name == "write_file" })
}

func TestSessionCeilingAfterHostUpgrade(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := integrationContext(t)
			model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
				if offersWrite(r) {
					return core.Reply{Text: "can write"}, nil
				}
				return core.Reply{Text: "read only"}, nil
			})
			cfg := Config{Model: model, Mode: core.ReadOnly, Toolset: toolset.Editor(), Root: t.TempDir()}
			if backend == "sqlite" {
				cfg.DataDir = t.TempDir()
			} else {
				cfg.Store = NewMemoryStore()
			}
			e := mustOpen(t, cfg)
			saved := mustCreate(t, e, SessionConfig{})
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			cfg.Mode = core.FullAccess
			e = mustOpen(t, cfg)
			s, err := e.Session(ctx, saved.ID)
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.Chat(ctx, "inspect")
			if err != nil || res.Text != "read only" {
				t.Fatalf("reopened session: %+v, %v", res, err)
			}
			run, err := e.Runs().Status(ctx, res.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if lease, err := e.Lease(ctx, run.TaskID); err != nil || lease.Mode != core.ReadOnly {
				t.Fatal(lease, err)
			}
			fresh := mustCreate(t, e, SessionConfig{})
			if res, err := fresh.Chat(ctx, "inspect"); err != nil || res.Text != "can write" {
				t.Fatal(res, err)
			}
		})
	}
}

func TestRecoveryCannotRestoreWritePermission(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	cfg := auditApprovalConfig(&calls)
	cfg.DataDir = t.TempDir()
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	res, err := s.Chat(ctx, "save")
	if err != nil || res.ApprovalID == "" {
		t.Fatal(res, err)
	}
	ap, err := e.Approvals().Get(ctx, res.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []core.AccessMode{core.ReadOnly, core.FullAccess} {
		cfg.Mode = mode
		e = mustOpen(t, cfg)
		if l, err := e.Lease(ctx, ap.TaskID); err != nil || l.Mode != core.ReadOnly {
			t.Fatal(l, err)
		}
		if _, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(ap.Version)); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
		if calls.Load() != 0 {
			t.Fatal("executed a stale approval")
		}
		if err = e.Close(); err != nil {
			t.Fatal(err)
		}
	}
	db := inspectDB(t, cfg.DataDir)
	defer db.Close()
	verifyDatabase(t, db)
	if n := scalar(t, db, "SELECT count(*) FROM quail_records WHERE bucket='grants'"); n != 0 {
		t.Fatal(n)
	}
	if n := scalar(t, db, "SELECT count(*) FROM quail_records WHERE bucket='approvals'"); n == 0 {
		t.Fatal("missing approval")
	}
}

func TestRetryChildRechecksNarrowedScope(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{Mode: core.WorkspaceWrite, DataDir: t.TempDir(), Root: t.TempDir(), Model: core.ModelFunc(calls.generate), Toolset: toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Edits)}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "project"})
	run, err := s.Send(ctx, "parent")
	if err != nil {
		t.Fatal(err)
	}
	parent := calls.next(t, ctx, false)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "check"})
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, true)
	if !offersWrite(first.req) {
		t.Fatal("setup expected a writable first attempt")
	}
	first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("invalid", "absent", "{}")}}
	if done, err := e.Agents().WaitAll(ctx, []string{child.ID}); err != nil || done[0].State != "Failed" {
		t.Fatal(done, err)
	}
	if _, err = e.Policy().Set(ctx, s.Scope, core.ReadOnly); err != nil {
		t.Fatal(err)
	}
	if next, err := e.Tasks().Retry(ctx, child.TaskID); err != nil || next.Number != 2 {
		t.Fatal(next, err)
	}
	second := calls.next(t, ctx, true)
	if offersWrite(second.req) {
		t.Fatal("retry restored a write tool")
	}
	if l, err := e.Lease(ctx, child.TaskID); err != nil || l.Mode != core.ReadOnly || l.Epoch != 2 {
		t.Fatal(l, err)
	}
	if got, err := read[taskRow](ctx, e, "tasks", child.TaskID); err != nil || got.Mode != core.ReadOnly {
		t.Fatalf("stale task mode: %+v %v", got, err)
	}
	second.answer <- core.Reply{Text: "retried"}
	if done, err := e.Agents().WaitAll(ctx, []string{child.ID}); err != nil || done[0].State != "Succeeded" {
		t.Fatal(done, err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "retried", "Succeeded")
}
