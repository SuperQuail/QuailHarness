package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/superquail/quailharness/core"
)

func fileSnapshotFixture(t *testing.T) (*rollbackFixture, RollbackRequest, FileCheckpoint) {
	t.Helper()
	ctx := t.Context()
	f := newRollbackFixture(t) // independent t.TempDir roots for files, runner and App
	fixtureGit(t, f.root, "init", "-q")
	q := RollbackRequest{SessionID: "one"}
	if _, err := f.e.Sessions().Create(ctx, SessionConfig{ID: q.SessionID, Scope: "shared"}); err != nil {
		t.Fatal(err)
	}
	f.edit(t, "a", "saved")
	cp, err := f.e.SaveFileCheckpoint(ctx, q, "first")
	if err != nil || cp.ID == "" || cp.SnapshotID == "" || cp.Source != "manual" || cp.Scope != "shared" || cp.CreatedAt.IsZero() {
		t.Fatal(cp, err)
	}
	f.edit(t, "a", "live")
	return f, q, cp
}

func TestFileCheckpointRestartAndRestoreBackup(t *testing.T) {
	ctx := t.Context()
	f, q, cp := fileSnapshotFixture(t)
	f.edit(t, "b", "deleted")
	cp, err := f.e.SaveFileCheckpoint(ctx, q, "second")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(f.root, "b")); err != nil {
		t.Fatal(err)
	}
	f.edit(t, "a", "external")
	f.edit(t, "c", "unrelated")
	f.close(t)
	f.open(t)
	items, err := f.e.FileCheckpoints(ctx, q)
	if err != nil || len(items) != 2 || items[0] != cp || items[1].Label != "first" {
		t.Fatal(items, err)
	}
	var paths []string
	f.e.cfg.Policy = core.AuthorizeFunc(func(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
		if _, err := f.e.FileCheckpoints(ctx, q); err != nil {
			return core.Decision{}, err
		}
		var args struct{ Path, Operation string }
		if json.Unmarshal(tc.Call.Args, &args) != nil || args.Operation != "restore" || tc.Scope != cp.Scope || tc.Call.Tool.Name != "write_file" {
			t.Fatal(tc)
		}
		paths = append(paths, args.Path)
		return core.Decision{Verdict: "allow"}, nil
	})
	p, err := f.e.PreviewFileRestore(ctx, q, cp.ID)
	if err != nil || p.Current == "" || p.After != cp.SnapshotID || len(p.Changes) != 3 || !slices.Equal(paths, []string{"a", "b", "c"}) {
		t.Fatal(p, paths, err)
	}
	for i, want := range []string{"modify", "add", "delete"} {
		if p.Changes[i].Path != paths[i] || p.Changes[i].Kind != want {
			t.Fatal(p.Changes)
		}
	}
	f.check(t, "a", "external")
	paths = nil
	backup, err := f.e.RestoreFileCheckpoint(ctx, q, cp.ID, p.Current)
	if err != nil || backup.SnapshotID != p.Current || backup.Source != "before_restore" || !slices.Equal(paths, []string{"a", "b", "c"}) {
		t.Fatal(backup, paths, err)
	}
	f.check(t, "a", "live")
	f.check(t, "b", "deleted")
	if _, err = os.Stat(filepath.Join(f.root, "c")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	f.close(t)
	f.open(t)
	items, err = f.e.FileCheckpoints(ctx, q)
	if err != nil || len(items) != 3 || items[0] != backup {
		t.Fatal(items, err)
	}
	p, err = f.e.PreviewFileRestore(ctx, q, backup.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.RestoreFileCheckpoint(ctx, q, backup.ID, p.Current); err != nil {
		t.Fatal(err)
	}
	f.check(t, "a", "external")
	f.check(t, "c", "unrelated")
	if _, err = os.Stat(filepath.Join(f.root, "b")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestFileCheckpointPreservesIgnoredPaths(t *testing.T) {
	ctx := t.Context()
	f, q, cp := fileSnapshotFixture(t)
	if err := os.MkdirAll(filepath.Join(f.root, ".git", "info"), 0700); err != nil {
		t.Fatal(err)
	}
	f.edit(t, ".git/info/exclude", "*.local\n")
	f.edit(t, "new.local", "keep")
	p, err := f.e.PreviewFileRestore(ctx, q, cp.ID)
	if err != nil || len(p.Changes) != 1 || p.Changes[0].Path != "a" {
		t.Fatal(p, err)
	}
	if _, err = f.e.RestoreFileCheckpoint(ctx, q, cp.ID, p.Current); err != nil {
		t.Fatal(err)
	}
	f.check(t, "a", "saved")
	f.check(t, "new.local", "keep")
	if live, err := f.r.CaptureCheckpoint(ctx, q.Workspace); err != nil || live.ID != p.After {
		t.Fatal("preview differed from applied result", live, err)
	}
}

func TestFileCheckpointSelectiveRollbackWithLargeFile(t *testing.T) {
	ctx := t.Context()
	f := newRollbackFixture(t)
	f.edit(t, "unrelated", "")
	if err := os.Truncate(filepath.Join(f.root, "unrelated"), (64<<20)+1); err != nil {
		t.Fatal(err)
	}
	run := f.write(t, "one", "edited", "ok")
	q := RollbackRequest{TaskID: run.TaskID}
	if _, err := f.e.SaveFileCheckpoint(ctx, q, "incomplete"); err == nil {
		t.Fatal("manual checkpoint accepted oversize file")
	}
	result, err := f.e.Rollback(ctx, q, nil, nil)
	if err != nil || result.State != "Applied" {
		t.Fatal(result, err)
	}
	if _, err := os.Stat(filepath.Join(f.root, "edited")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("edit remained", err)
	}
	q.RollbackID = result.ID
	if redo, err := f.e.Redo(ctx, q, nil, nil); err != nil || redo.State != "Applied" {
		t.Fatal(redo, err)
	}
	f.check(t, "edited", "ok")
	if st, err := os.Stat(filepath.Join(f.root, "unrelated")); err != nil || st.Size() != (64<<20)+1 {
		t.Fatal("unrelated file changed", st, err)
	}
}

func TestFileCheckpointChangesDuringAuthorization(t *testing.T) {
	ctx := t.Context()
	f, q, cp := fileSnapshotFixture(t)
	p, err := f.e.PreviewFileRestore(ctx, q, cp.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.e.cfg.Policy = core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		f.edit(t, "a", "concurrent")
		return core.Decision{Verdict: "allow"}, nil
	})
	if _, err = f.e.RestoreFileCheckpoint(ctx, q, cp.ID, p.Current); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	f.check(t, "a", "concurrent")
	f.e.cfg.Policy = nil
	p, err = f.e.PreviewFileRestore(ctx, q, cp.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.e.cfg.Policy = core.AuthorizeFunc(func(ctx context.Context, _ core.ToolContext) (core.Decision, error) {
		err := f.e.store.Update(ctx, func(tx Transaction) error {
			s, err := get[sessionRow](tx, "sessions", q.SessionID)
			if err != nil {
				return err
			}
			s.Busy = "active"
			return put(tx, "sessions", s.ID, s)
		})
		return core.Decision{Verdict: "allow"}, err
	})
	if _, err = f.e.RestoreFileCheckpoint(ctx, q, cp.ID, p.Current); !errors.Is(err, core.ErrBusy) {
		t.Fatal(err)
	}
	f.check(t, "a", "concurrent")
}

func TestFileCheckpointGuards(t *testing.T) {
	ctx := t.Context()
	f, q, cp := fileSnapshotFixture(t)
	p, err := f.e.PreviewFileRestore(ctx, q, cp.ID)
	if err != nil {
		t.Fatal(err)
	}
	reject := func(req RollbackRequest, version string, want error) {
		t.Helper()
		if _, err := f.e.RestoreFileCheckpoint(ctx, req, cp.ID, version); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
		f.check(t, "a", "live")
	}
	reject(q, "", core.ErrInvalid)
	reject(RollbackRequest{SessionID: q.SessionID, ChangeSetID: "one"}, p.Current, core.ErrInvalid)
	f.edit(t, "extra", "late")
	reject(q, p.Current, core.ErrConflict)
	if err = os.Remove(filepath.Join(f.root, "extra")); err != nil {
		t.Fatal(err)
	}
	other := RollbackRequest{SessionID: "two"}
	if _, err = f.e.Sessions().Create(ctx, SessionConfig{ID: other.SessionID, Scope: cp.Scope}); err != nil {
		t.Fatal(err)
	}
	if items, err := f.e.FileCheckpoints(ctx, other); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	reject(other, p.Current, core.ErrDenied)
	f.e.cfg.Mode = core.ReadOnly
	reject(q, p.Current, core.ErrDenied)
	if _, err = f.e.SaveFileCheckpoint(ctx, q, "blocked"); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	f.e.cfg.Mode = core.WorkspaceWrite
	root, err := f.r.WorkspaceRoot(ctx, q.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	key := digest(raw([]any{root, q.Workspace}))
	rollbackWriters.Store(key, true)
	defer rollbackWriters.Delete(key)
	reject(q, p.Current, core.ErrBusy)
	rollbackWriters.Delete(key)
	f.e.cfg.Policy = core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "deny"}, nil
	})
	reject(q, p.Current, core.ErrDenied)
	if _, err = f.e.PreviewFileRestore(ctx, q, cp.ID); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if items, err := f.e.FileCheckpoints(ctx, q); err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	f.close(t)
	f.root = t.TempDir()
	f.open(t)
	f.edit(t, "a", "live")
	reject(q, p.Current, core.ErrDenied)
	if items, err := f.e.FileCheckpoints(ctx, q); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}
