package app

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestRollbackUncertain(t *testing.T) {
	ctx := t.Context()
	f := newRollbackFixture(t)
	run := f.write(t, "one", "a", "external")
	// Simulate an observation lacking a verified file receipt on the same action.
	records, err := filepath.Glob(filepath.Join(f.state, "checkpoints", "*", "history-*", "*.json"))
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	data, err := os.ReadFile(records[0])
	if err != nil {
		t.Fatal(err)
	}
	var set local.ChangeSet
	if err = json.Unmarshal(data, &set); err != nil {
		t.Fatal(err)
	}
	set.Uncertain = true
	if err = os.WriteFile(records[0], raw(set), 0600); err != nil {
		t.Fatal(err)
	}
	f.write(t, "one", "b", "clean")
	for _, q := range []RollbackRequest{{SessionID: "one"}, {TaskID: run.TaskID}, {RunID: run.ID}} {
		_, err = f.e.Rollback(ctx, q, nil, nil)
		var uncertain *UncertainChangeSetError
		if !errors.As(err, &uncertain) || len(uncertain.ChangeSetIDs) != 1 || uncertain.ChangeSetIDs[0] != set.ID {
			t.Fatal(err)
		}
		f.check(t, "a", "external")
		f.check(t, "b", "clean")
	}
	res, err := f.e.Rollback(ctx, RollbackRequest{SessionID: "one", ChangeSetID: set.ID}, nil, nil)
	if err != nil || res.State != "Applied" {
		t.Fatal(res, err)
	}
	if _, err = os.Stat(filepath.Join(f.root, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	f.check(t, "b", "clean")
}

func TestRollbackProcessLock(t *testing.T) {
	if path := os.Getenv("QUAIL_TEST_ROLLBACK_LOCK"); path != "" {
		file, err := os.OpenFile(path, os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err = lockRollbackFile(file); !errors.Is(err, core.ErrBusy) {
			t.Fatal("second process entered locked workspace", err)
		}
		return
	}
	file, err := os.CreateTemp(t.TempDir(), "lock")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err = lockRollbackFile(file); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRollbackProcessLock$")
	cmd.Env = append(os.Environ(), "QUAIL_TEST_ROLLBACK_LOCK="+file.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}

func TestRollbackGuard(t *testing.T) {
	ctx := t.Context()
	f := newRollbackFixture(t)
	run := f.write(t, "one", "a", "mine")
	q := RollbackRequest{SessionID: "one"}
	mutateTask := func(mode core.AccessMode, state string) {
		t.Helper()
		err := f.e.store.Update(ctx, func(tx Transaction) error {
			task, err := get[taskRow](tx, "tasks", run.TaskID)
			if err != nil {
				return err
			}
			task.Mode, task.State = mode, state
			return put(tx, "tasks", task.ID, task)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	mutateTask(core.ReadOnly, "Succeeded")
	if _, err := f.e.Rollback(ctx, q, nil, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	mutateTask(core.WorkspaceWrite, "Running")
	if _, err := f.e.Rollback(ctx, q, nil, nil); !errors.Is(err, core.ErrBusy) {
		t.Fatal(err)
	}
	mutateTask(core.WorkspaceWrite, "Succeeded")
	f.check(t, "a", "mine")
	other := f.e.cfg.Root
	f.e.cfg.Root = t.TempDir()
	if _, err := f.e.Rollback(ctx, q, nil, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	f.e.cfg.Root = other
	res, err := f.e.Rollback(ctx, q, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.Redo(ctx, q, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.Rollback(ctx, q, nil, nil); err != nil {
		t.Fatal(err)
	}
	q.RollbackID = res.ID
	if _, err = f.e.Redo(ctx, q, nil, nil); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(f.root, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestRollbackPending(t *testing.T) {
	for _, current := range []string{"before", "after", "other"} {
		log := rollbackLog{Pending: &rollbackRecord{Result: RollbackResult{Before: "before", After: "after"}}}
		err := settleRollback(&log, current)
		if current == "other" {
			if !errors.Is(err, core.ErrOutcomeUnknown) || log.Pending == nil {
				t.Fatal(log, err)
			}
			continue
		}
		if err != nil || log.Pending != nil || (len(log.Records) == 1) != (current == "after") {
			t.Fatal(log, err)
		}
	}
}
