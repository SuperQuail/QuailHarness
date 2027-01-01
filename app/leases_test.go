package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type leaseTestRunner chan core.ToolContext

func (r leaseTestRunner) ValidateWorkspace(_ context.Context, w core.WorkspaceRef) error {
	if w.Version != "v1" {
		return core.ErrConflict
	}
	return nil
}

func (r leaseTestRunner) Run(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
	r <- tc
	return raw("file contents"), nil
}

func TestIsolatedChildrenAndLeaseRevocation(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	runner := make(leaseTestRunner, 2)
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: core.ModelFunc(calls.generate), Mode: core.WorkspaceWrite, Toolset: toolset.Editor().With(toolset.Delegation), Runner: runner, Policy: core.AuthorizeFunc(permitForTest)})
	run, parent := startAgentRun(t, ctx, e, calls)
	spawn := func(id, version string) (Child, error) {
		return e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect", Isolation: "isolated", Workspace: core.WorkspaceRef{ID: id, Version: version}})
	}
	if _, err := spawn("a", "stale"); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	a, err := spawn("a", "v1")
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, true)
	lease, err := e.Lease(ctx, a.TaskID)
	if err != nil || lease.RevokedAt != nil || lease.Epoch != 1 || lease.ResourceRef != "a" || lease.ResourceVersion != "v1" || lease.Mode != core.WorkspaceWrite {
		t.Fatal(lease, err)
	}
	if _, err = spawn("a", "v1"); !errors.Is(err, core.ErrBusy) {
		t.Fatal(err)
	}
	b, err := spawn("b", "v1")
	if err != nil {
		t.Fatal(err)
	}
	second := calls.next(t, ctx, true)
	first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("read", "read_file", `{"path":"info.txt"}`)}}
	followup := calls.next(t, ctx, true)
	select {
	case tc := <-runner:
		if tc.LeaseID != lease.ID || tc.LeaseEpoch != lease.Epoch || tc.Workspace.ID != "a" || tc.TaskID != a.TaskID {
			t.Fatal(tc)
		}
	default:
		t.Fatal(followup.req.Messages)
	}
	followup.answer <- core.Reply{Text: "checked A"}
	second.answer <- core.Reply{Text: "checked B"}
	if _, err = e.Agents().WaitAll(ctx, []string{a.ID, b.ID}); err != nil {
		t.Fatal(err)
	}
	for _, child := range []Child{a, b} {
		released, err := e.Lease(ctx, child.TaskID)
		if err != nil || released.RevokedAt == nil {
			t.Fatal(released, err)
		}
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "checked A", "Succeeded")
}
