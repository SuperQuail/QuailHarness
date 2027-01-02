package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func trackedRunner(t *testing.T, cfg Config) *Runner {
	t.Helper()
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}
func TestCheckpointLifecycle(t *testing.T) {
	ctx := t.Context()
	cfg := Config{Root: t.TempDir(), StateDir: t.TempDir()}
	r := trackedRunner(t, cfg)
	tc := core.ToolContext{Root: cfg.Root, Mode: core.FullAccess, TaskID: "task", RunID: "run", ActionID: "action", CallID: "call"}
	for _, p := range []string{".env", ".quail-cache", "secret.pem"} {
		if err := os.WriteFile(filepath.Join(cfg.Root, p), []byte("secret"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write := treeWrite(tc, "note")
	for range 2 {
		if _, err := r.Run(ctx, write); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r = trackedRunner(t, cfg)
	if _, err := r.Run(ctx, write); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	sets, err := r.ChangeSets(ctx, tc.Workspace)
	if err != nil || len(sets) != 1 {
		t.Fatal(sets, err)
	}
	s := sets[0]
	if s.TaskID != tc.TaskID || s.RunID != tc.RunID || s.ActionID != tc.ActionID || s.Uncertain || len(s.Changes) != 1 || s.Changes[0].Path != "note" {
		t.Fatal(s)
	}
	b, err := r.ReadCheckpoint(ctx, s.After, "note")
	if err != nil || string(b) != "task" {
		t.Fatal(string(b), err)
	}
	if _, err = r.ReadCheckpoint(ctx, s.After, ".env"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	other := trackedRunner(t, Config{Root: t.TempDir(), StateDir: cfg.StateDir})
	if _, err = other.ReadCheckpoint(ctx, s.After, "note"); err == nil {
		t.Fatal("foreign snapshot")
	}
	dir := t.TempDir()
	if err = r.MaterializeCheckpoint(ctx, s.After, dir); err != nil {
		t.Fatal(err)
	}
	if err = r.MaterializeCheckpoint(ctx, s.Before, dir); err == nil {
		t.Fatal("nonempty destination")
	}
	undo, err := r.PlanBetween(ctx, s.After, s.Before, s.After)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewChange(ctx, undo, nil)
	if err != nil || preview.ID != s.Before {
		t.Fatal(preview, err)
	}
	if err = os.WriteFile(filepath.Join(cfg.Root, "external"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = r.ApplyChange(ctx, tc.Workspace, undo, nil); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	undo, err = r.PlanChange(ctx, tc.Workspace, s.After, s.Before)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.ApplyChange(ctx, tc.Workspace, undo, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(cfg.Root, "note")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err = r.RecoverCheckpoints(ctx, tc.Workspace); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(cfg.Root, "external")); err != nil {
		t.Fatal(err)
	}
}

func TestCheckpointProjection(t *testing.T) {
	ctx := t.Context()
	r := trackedRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir()})
	tc := core.ToolContext{Root: r.cfg.Root, TaskID: "mine", Mode: core.FullAccess}
	write := treeWrite(tc, "mine")
	track, err := r.track(ctx, write)
	if err != nil {
		t.Fatal(err)
	}
	data, err := core.RunLocalTool(ctx, tc.Root, r.identity, write.Call)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(tc.Root, "external"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = track.finish(data); err != nil {
		t.Fatal(err)
	}
	sets, err := r.ChangeSets(ctx, tc.Workspace)
	if err != nil || len(sets) != 1 {
		t.Fatal(sets, err)
	}
	s := sets[0]
	diff, err := r.CheckpointChanges(ctx, s.Before, s.After)
	if err != nil || !slices.Equal(s.Changes, diff) || len(diff) != 1 || diff[0].Path != "mine" {
		t.Fatal(diff, err)
	}
}

func TestCheckpointProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" {
		return
	}
	switch os.Args[3] {
	case "write-and-wait":
		if err := os.WriteFile("shell-note", []byte("written"), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
	case "probe":
		r := trackedRunner(t, Config{Root: os.Args[4], StateDir: os.Args[5]})
		if _, err := r.CaptureCheckpoint(t.Context(), core.WorkspaceRef{}); !errors.Is(err, core.ErrConflict) {
			t.Fatal(err)
		}
	}
}
func TestCheckpointJob(t *testing.T) {
	cfg := Config{Root: t.TempDir(), StateDir: t.TempDir()}
	r := trackedRunner(t, cfg)
	other := trackedRunner(t, cfg)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tc := core.ToolContext{Root: cfg.Root, Mode: core.FullAccess, AllowBackground: true, TaskID: "shell"}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := tool(tc, "exec_command", map[string]any{"argv": []string{exe, "-test.run=^TestCheckpointProcess$", "--", "write-and-wait"}, "background": true})
	j := run(t, r, cmd)
	for {
		if _, err = os.Stat(filepath.Join(cfg.Root, "shell-note")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	probe := exec.CommandContext(ctx, exe, "-test.run=^TestCheckpointProcess$", "--", "probe", cfg.Root, cfg.StateDir)
	probe.Dir = cfg.Root
	if out, err := probe.CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	if _, err = other.Run(ctx, treeWrite(tc, "blocked")); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if err = other.RecoverCheckpoints(ctx, tc.Workspace); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err = r.Run(ctx, j.control(tc, "job_stop")); err != nil {
		t.Fatal(err)
	}
	if _, err = r.WaitJob(ctx, j.ID, j.Ref); err != nil {
		t.Fatal(err)
	}
	sets, err := other.ChangeSets(ctx, tc.Workspace)
	if err != nil || len(sets) != 1 || !sets[0].Uncertain || len(sets[0].Changes) != 1 || sets[0].Changes[0].Path != "shell-note" {
		t.Fatal(sets, err)
	}
	run(t, r, child(t, tc, "sleep", map[string]any{"background": true}))
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = other.CaptureCheckpoint(ctx, tc.Workspace); err != nil {
		t.Fatal(err)
	}
}
func TestCheckpointConcurrentReceipts(t *testing.T) {
	ctx := t.Context()
	r := trackedRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir()})
	tc := core.ToolContext{Root: r.cfg.Root, Mode: core.FullAccess, TaskID: "task", ActionID: "same", CallID: "call"}
	write := treeWrite(tc, "one")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.Run(canceled, write); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	results := make(chan error, 16)
	for range cap(results) {
		go func() { _, err := r.Run(ctx, write); results <- err }()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	tc.ActionID = "failed"
	if _, err := r.Run(ctx, treeWrite(tc, "one")); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	tc.ActionID = "second"
	if _, err := r.Run(ctx, treeWrite(tc, "two")); err != nil {
		t.Fatal(err)
	}
	sets, err := r.ChangeSets(ctx, tc.Workspace)
	if err != nil || len(sets) != 2 || sets[0].ActionID != "same" || sets[1].ActionID != "second" || sets[0].After != sets[1].Before {
		t.Fatal(sets, err)
	}
}

func TestCheckpointStateBoundary(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "state")
	if r, err := New(Config{Root: root, StateDir: inside}); err == nil {
		r.Close()
		t.Fatal("accepted nested state")
	}
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	r := trackedRunner(t, Config{Root: root})
	if _, err := r.CaptureCheckpoint(t.Context(), core.WorkspaceRef{}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
}
