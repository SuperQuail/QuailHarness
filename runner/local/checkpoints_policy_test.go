package local

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestCheckpointOversizedDoesNotBlockCommandOrUndo(t *testing.T) {
	ctx := t.Context()
	cfg := Config{Root: t.TempDir(), StateDir: t.TempDir()}
	r := trackedRunner(t, cfg)
	tc := core.ToolContext{Root: cfg.Root, Mode: core.FullAccess, TaskID: "mine"}
	big := filepath.Join(cfg.Root, "bundle")
	if err := os.WriteFile(big, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, (64<<20)+1); err != nil {
		t.Fatal(err)
	}
	call := tool(tc, "exec_command", map[string]any{"argv": shellArgs("echo checkpoint-ok")})
	raw, err := r.Run(ctx, call)
	var receipt struct {
		Skipped int  `json:"checkpoint_skipped"`
		Code    *int `json:"exit_code"`
	}
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Code == nil || *receipt.Code != 0 || receipt.Skipped != 1 {
		t.Fatalf("command failed: %s %v", raw, err)
	}
	if _, err = r.Run(ctx, treeWrite(tc, "note")); err != nil {
		t.Fatal(err)
	}
	sets, err := r.ChangeSets(ctx, tc.Workspace)
	if err != nil || len(sets) != 1 || len(sets[0].Changes) != 1 || sets[0].Changes[0].Path != "note" {
		t.Fatal(sets, err)
	}
	s := sets[0]
	if _, err = r.CaptureCheckpoint(ctx, tc.Workspace); !errors.Is(err, ErrCheckpointFailed) {
		t.Fatal("manual snapshot silently lost bundle")
	}
	if err = r.MaterializeCheckpoint(ctx, s.Before, t.TempDir()); err == nil {
		t.Fatal("partial snapshot accepted for copying")
	}
	live, _, err := r.CaptureForRollback(ctx, tc.Workspace)
	if err != nil || live.ID != s.After {
		t.Fatal(live, err)
	}
	plan, err := r.PlanBetween(ctx, s.After, s.Before, live.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.ApplyChange(ctx, tc.Workspace, plan, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(cfg.Root, "note")); !os.IsNotExist(err) {
		t.Fatal("note was not undone", err)
	}
	if st, err := os.Stat(big); err != nil || st.Size() != (64<<20)+1 {
		t.Fatal("bundle changed", st, err)
	}
}

func TestCheckpointGitIgnoresOnlyUntracked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	ctx := t.Context()
	f := b0Setup(t, false)
	f.write("cache/version", "tracked")
	f.git("add", "cache/version")
	f.write(".gitignore", "cache/\n*.ignored\n")
	f.write("cache/temp", "ignored")
	f.write("n/a b.ignored", "ignored")
	f.write("untracked", "kept")
	f.write(".env", "excluded")
	t.Setenv("GIT_DIR", t.TempDir())
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "empty"))
	var prefs Preferences
	r := trackedRunner(t, Config{Root: f.root, StateDir: f.state, Preferences: func() Preferences { return prefs }})
	ref := core.WorkspaceRef{}
	first, err := r.CaptureCheckpoint(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{"cache/version": "tracked", "untracked": "kept"} {
		got, err := r.ReadCheckpoint(ctx, first.ID, file)
		if err != nil || string(got) != text {
			t.Fatal(file, string(got), err)
		}
	}
	for _, p := range []string{"cache/temp", "n/a b.ignored", ".env"} {
		if _, err := r.ReadCheckpoint(ctx, first.ID, p); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("excluded file captured", p, err)
		}
	}
	dest := t.TempDir()
	if err = r.MaterializeCheckpoint(ctx, first.ID, dest); err != nil {
		t.Fatal(err)
	}
	if v := b0Read(t, dest, "cache/version"); v != "tracked" {
		t.Fatal(v)
	}
	prefs.Checkpoints.IncludeGitIgnored = true
	second, err := r.CaptureCheckpoint(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := r.ReadCheckpoint(ctx, second.ID, "cache/temp"); err != nil || string(b) != "ignored" {
		t.Fatal(string(b), err)
	}
	if _, err := r.ReadCheckpoint(ctx, second.ID, ".env"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("included reserved path", err)
	}
	if diff, err := r.CheckpointChanges(ctx, first.ID, second.ID); err != nil || len(diff) != 0 {
		t.Fatal("a change of coverage is not a file edit", diff, err)
	}
}

func TestCheckpointDisabledPreservesLockAndAdmission(t *testing.T) {
	ctx := t.Context()
	cfg := Config{Root: t.TempDir(), StateDir: t.TempDir(), Checkpoints: CheckpointPolicy{Disabled: true}}
	r := trackedRunner(t, cfg)
	tc := core.ToolContext{Root: cfg.Root, Mode: core.FullAccess, TaskID: "mine", CallID: "c", ActionID: "a"}
	call := treeWrite(tc, "one")
	a, err := r.track(ctx, call)
	if err != nil || !a.disabled() {
		t.Fatal(err)
	}
	other := trackedRunner(t, cfg)
	if _, err := other.CaptureCheckpoint(ctx, tc.Workspace); !errors.Is(err, core.ErrConflict) {
		t.Fatal("no workspace lock", err)
	}
	b0Write(t, cfg.Root, "one", "mine")
	if err := a.finish(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Run(ctx, call); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("missing anti-replay marker", err)
	}
	if sets, err := other.ChangeSets(ctx, tc.Workspace); err != nil || len(sets) != 0 {
		t.Fatal(sets, err)
	}
	s, err := r.CaptureCheckpoint(ctx, tc.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := r.ReadCheckpoint(ctx, s.ID, "one"); err != nil || string(b) != "mine" {
		t.Fatal("manual snapshot disabled", string(b), err)
	}
}

func TestCheckpointStorageFailureStopsWrite(t *testing.T) {
	ctx := t.Context()
	r := trackedRunner(t, Config{Root: t.TempDir(), StateDir: t.TempDir()})
	tc := core.ToolContext{Root: r.cfg.Root, Mode: core.FullAccess, TaskID: "mine"}
	// A malformed stored object must not be treated as a skipped user file.
	b0Write(t, tc.Root, "known", "content")
	b0Write(t, r.storeDir, "blob-"+copyVersion([]byte("content")), "bad")
	if _, err := r.Run(ctx, treeWrite(tc, "blocked")); !errors.Is(err, ErrCheckpointFailed) {
		t.Fatal("missing checkpoint error", err)
	}
	if _, err := os.Stat(filepath.Join(tc.Root, "blocked")); !os.IsNotExist(err) {
		t.Fatal("write ran despite storage failure", err)
	}
}
