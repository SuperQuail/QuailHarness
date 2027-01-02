package app

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/core"
)

func TestLocalRecoveryPendingSignals(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	db, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct {
		name, bucket, data string
		pending            bool
	}{
		{"worker", "tasks", `{"Role":"main","State":"Running","RunID":"r"}`, true},
		{"child", "tasks", `{"Role":"delegate","State":"Queued","RunID":"r"}`, true},
		{"manual", "tasks", `{"Role":"","State":"Running","RunID":"r"}`, false},
		{"terminal", "tasks", `{"Role":"main","State":"Unknown","RunID":"r"}`, false},
		{"lost-receipt", "tool_calls", `{"RunID":"r","Result":{"State":"Running"}}`, true},
		{"host-spawn", "tool_calls", `{"HostSpawn":true,"RunID":"r","Result":{"State":"Pending"}}`, true},
		{"receipt", "tool_calls", `{"RunID":"r","Result":{"State":"Succeeded"}}`, false},
		{"delegation", "instances", `{"RunID":"r","State":"CancelRequested"}`, true},
		{"approval", "approvals", `{"RunID":"r","State":"Pending","Scope":"another"}`, true},
		{"expired", "approvals", `{"RunID":"r","State":"Expired"}`, false},
		{"managed", "jobs", `{"Managed":true,"State":"Running"}`, true},
		{"unmanaged", "jobs", `{"Managed":false,"State":"Running"}`, false},
		{"settled", "jobs", `{"Managed":true,"State":"Unknown"}`, false},
		{"stopped", "jobs", `{"Managed":true,"State":"Exited"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.Transact(ctx, false, func(tx *store.Tx) error {
				return tx.RecordPut(tc.bucket, "key", []byte(tc.data))
			}); err != nil {
				t.Fatal(err)
			}
			if got, err := LocalRecoveryCandidate(ctx, dir); err != nil || (got != nil) != tc.pending {
				t.Errorf("pending = %v, want %v, err = %v", got, tc.pending, err)
			}
			if err := db.Transact(ctx, false, func(tx *store.Tx) error { return tx.RecordDelete(tc.bucket, "key") }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLocalRecoveryPendingFramesAndLeases(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	db, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	owner, err := store.NewOwner(db.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	write := func(fn func(*store.Tx) error) {
		t.Helper()
		if err := db.Transact(ctx, false, fn); err != nil {
			t.Fatal(err)
		}
	}
	pending := func(want bool) {
		t.Helper()
		if got, err := LocalRecoveryCandidate(ctx, dir); err != nil || (got != nil) != want {
			t.Fatalf("pending = %v, want %v, err = %v", got, want, err)
		}
	}
	write(func(tx *store.Tx) error {
		if err := tx.RecordPut("tasks", "t", raw(taskRow{Role: "main", Task: Task{ID: "t", RunID: "r", State: "Failed"}})); err != nil {
			return err
		}
		return tx.RecordPut("frames", "t", raw(executionFrame{InFlight: true}))
	})
	pending(true)
	write(func(tx *store.Tx) error { return tx.RecordPut("run_owners", "r", raw(owner.ID)) })
	pending(false)
	write(func(tx *store.Tx) error {
		return tx.RecordPut("jobs", "j", raw(jobRow{ID: "j", OwnerID: owner.ID, State: "Running", Managed: true}))
	})
	pending(false)
	// A live run in one session must not mask a different, abandoned run.
	write(func(tx *store.Tx) error {
		if err := tx.Client.Run.Create().SetID("old").SetSessionID("s").SetState("Running").SetStartedAt(time.Now().UTC().Add(-time.Hour)).Exec(ctx); err != nil {
			return err
		}
		return tx.Client.Run.Create().SetID("new").SetSessionID("s").SetState("Succeeded").SetStartedAt(time.Now().UTC()).Exec(ctx)
	})
	pending(true)
	write(func(tx *store.Tx) error { return tx.RecordPut("run_owners", "old", raw(owner.ID)) })
	pending(false)
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	abandoned := filepath.Join(dir, "owners", owner.ID)
	if err := os.WriteFile(abandoned, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	pending(true)
	if contents, err := os.ReadFile(abandoned); err != nil || string(contents) != "old" {
		t.Fatal("probe removed the abandoned lease", err)
	}
	write(func(tx *store.Tx) error { return tx.RecordPut("run_owners", "old", raw("../invalid")) })
	if got, err := LocalRecoveryCandidate(ctx, dir); got != nil || !errors.Is(err, store.ErrIndexUnavailable) {
		t.Fatal("unverified owner was accepted", got, err)
	}
}

func TestLocalRecoveryPendingPeer(t *testing.T) {
	ctx := integrationContext(t)
	const marker = "cold-index-peer"
	if n := len(os.Args); n >= 4 && os.Args[n-3] == marker {
		dir, runID := os.Args[n-2], os.Args[n-1]
		page, err := ReadSessionIndex(ctx, dir, nil, "", Page{})
		if err != nil || len(page.Items) != 1 || page.Items[0].Run.ID != runID || page.Items[0].Run.State != "Running" {
			t.Fatal("uncommitted or stale WAL snapshot", page, err)
		}
		if got, err := LocalRecoveryCandidate(ctx, dir); err != nil || got != nil {
			t.Fatal("active peer", got, err)
		}
		return
	}
	dir := t.TempDir()
	calls := make(agentTestModel)
	e := mustOpen(t, Config{DataDir: dir, Model: core.ModelFunc(calls.generate)})
	_, run, call := blockedRun(t, ctx, e, calls, "active")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLocalRecoveryPendingPeer$", "--", marker, dir, run.ID)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cold index process: %v %s", err, out)
	}
	call.answer <- core.Reply{Text: "finished"}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	if got, err := LocalRecoveryCandidate(ctx, dir); err != nil || got != nil {
		t.Fatal("completed peer", got, err)
	}
}
