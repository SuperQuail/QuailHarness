package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/workspacelock"
)

func TestLocalCommandLaunchClassifier(t *testing.T) {
	var classifier core.CommandFailureClassifier = &Runner{}
	for _, tc := range []struct {
		err  error
		code string
	}{
		{ErrShellNotFound, "shell_not_found"},
		{ErrExecutableNotFound, "executable_not_found"},
		{ErrProcessStart, "process_start_failed"},
		{errors.Join(ErrProcessStart, ErrSandboxAccessDenied), "sandbox_access_denied"},
		{ErrCheckpointFailed, "checkpoint_failed"},
		{errors.Join(ErrProcessStart, core.ErrOutcomeUnknown), ""},
		{errors.Join(ErrProcessStart, context.Canceled), ""},
		{errors.New(ErrProcessStart.Error()), ""},
	} {
		if got := classifier.CommandFailureCode(tc.err); got != tc.code {
			t.Fatalf("%v: got %q, want %q", tc.err, got, tc.code)
		}
	}
}

func TestCommandQueueAndSnapshotDoNotConsumeExecutionTime(t *testing.T) {
	r := trackedRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir()})
	tc := core.ToolContext{Root: r.cfg.Root, Mode: core.FullAccess, ActionID: "one", CallID: "first"}
	release, _, err := r.lockDirectory(r.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	unlock := sync.OnceFunc(release)
	defer unlock()
	var queued, started int
	ctx := WithExecution(t.Context(), Execution{
		OnQueued: func() {
			queued++
			// Hold admission past the command's entire execution budget.
			time.Sleep(40 * time.Millisecond)
			unlock()
		},
		OnStarted: func() { started++ },
	})
	call := child(t, tc, "sleep", map[string]any{"timeout_ms": 10})
	data, err := core.RunBuiltin(ctx, r, call, false)
	got := parse(t, data, err)
	if got.State != "Stopped" || !got.TimedOut || queued != 1 || started != 1 {
		t.Fatalf("want one launch and a confirmed stop, queued=%d started=%d receipt=%+v", queued, started, got)
	}
	again, err := core.RunBuiltin(ctx, r, call, false)
	if err != nil || string(again) != string(data) || started != 1 {
		t.Fatalf("lost receipt or duplicate launch: %s %v starts=%d", again, err, started)
	}
}

func TestLocalCommandPrelaunchFailure(t *testing.T) {
	for _, test := range []struct {
		name string
		want error
		code string
	}{
		{"slot", core.ErrQueueTimeout, "queue_timeout"},
		{"lock", core.ErrQueueTimeout, "queue_timeout"},
		{"snapshot", core.ErrCheckpointTimeout, "checkpoint_timeout"},
		{"group-snapshot", core.ErrCheckpointTimeout, "checkpoint_timeout"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := Config{Root: t.TempDir(), StateDir: t.TempDir(), Scheduler: &Scheduler{},
				Preferences: func() Preferences {
					return Preferences{Parallelism: Parallelism{Enabled: true, WorkspaceLimit: 1, GlobalLimit: 1}}
				},
			}
			if test.want == core.ErrQueueTimeout {
				cfg.CommandQueueTimeout = 30 * time.Millisecond
			} else {
				cfg.CommandCheckpointTimeout = time.Nanosecond
			}
			r := trackedRunner(t, cfg)
			ex := Execution{OnStarted: func() { t.Error("command ran despite pre-launch failure") }}
			switch test.name {
			case "slot":
				release, err := r.acquireSlot(t.Context(), core.ToolContext{})
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			case "lock":
				release, _, err := r.lockDirectory(cfg.Root)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			case "group-snapshot":
				ex.GroupID = "parallel"
			}
			ctx := WithExecution(t.Context(), ex)
			tc := core.ToolContext{Root: cfg.Root, Mode: core.FullAccess, ActionID: "one", CallID: "first", TaskID: "task", RunID: "run"}
			call := child(t, tc, "exit", map[string]any{"timeout_ms": 1500})
			for range 2 {
				data, err := core.RunBuiltin(ctx, r, call, false)
				if len(data) != 0 || !errors.Is(err, test.want) || errors.Is(err, core.ErrOutcomeUnknown) {
					t.Fatalf("want confirmed pre-launch failure %v, got %s %v", test.want, data, err)
				}
			}
			receipt, err := r.Reconcile(ctx, tc.ActionID)
			if err != nil || receipt.State != "Failed" || receipt.Failure == nil || receipt.Failure.Code != test.code {
				t.Fatalf("unexpected reconciled outcome: %+v %v", receipt, err)
			}
			if entries, err := filepath.Glob(filepath.Join(r.storeDir, "history-*", "action-*")); err != nil || len(entries) != 0 {
				t.Fatalf("unexpected admission marker: %v %v", entries, err)
			}
			if len(r.writes.groups) != 0 || len(r.scheduler.pool.waiting) != 0 || test.name != "slot" && r.scheduler.active != 0 {
				t.Fatal("leaked scheduling state")
			}
		})
	}
}

func TestLocalCommandColdSnapshotLongerThanExecution(t *testing.T) {
	r := trackedRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir()})
	for i := range 24 {
		name := strconv.Itoa(i)
		if err := os.WriteFile(filepath.Join(r.cfg.Root, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tc := core.ToolContext{Root: r.cfg.Root, Mode: core.FullAccess, ActionID: "cold", CallID: "once"}
	started := 0
	ctx := WithExecution(t.Context(), Execution{OnStarted: func() { started++ }})
	data, err := core.RunBuiltin(ctx, r, child(t, tc, "sleep", map[string]any{"timeout_ms": 1}), false)
	got := parse(t, data, err)
	if got.State != "Stopped" || !got.TimedOut || started != 1 {
		t.Fatalf("expected a confirmed stop after snapshot, starts=%d receipt=%+v", started, got)
	}
	// A prior admission must never be mistaken for a fresh launch failure.
	other := trackedRunner(t, Config{Root: r.cfg.Root, StateDir: r.cfg.StateDir, CommandCheckpointTimeout: time.Nanosecond})
	if _, err := core.RunBuiltin(ctx, other, child(t, tc, "sleep", map[string]any{"timeout_ms": 1}), false); !errors.Is(err, core.ErrOutcomeUnknown) || started != 1 {
		t.Fatalf("lost prior admission: err=%v starts=%d", err, started)
	}
}

func TestCloseCancelsCommandPreparation(t *testing.T) {
	r := trackedRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir()})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Leave the command blocked inside Capture, after it holds the workspace
	// write lock. Close must cancel this wait before the host deadline.
	if _, err := r.CaptureCheckpoint(ctx, core.WorkspaceRef{}); err != nil {
		t.Fatal(err)
	}
	locks, err := filepath.Glob(filepath.Join(r.storeDir, "lock-*"))
	if err != nil || len(locks) != 1 {
		t.Fatalf("snapshot lock: %v %v", locks, err)
	}
	release, err := workspacelock.Try(locks[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tc := core.ToolContext{Root: r.cfg.Root, Mode: core.FullAccess, ActionID: "closing", CallID: "once"}
	call := child(t, tc, "exit", nil)
	done := make(chan error, 1)
	go func() {
		_, err := core.RunBuiltin(ctx, r, call, false)
		done <- err
	}()
	for {
		history, err := filepath.Glob(filepath.Join(r.storeDir, "history-*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(history) != 0 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("runner finished before scan: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, os.ErrClosed) || ctx.Err() != nil {
		t.Fatalf("close did not cancel snapshot: %v %v", err, ctx.Err())
	}
}
