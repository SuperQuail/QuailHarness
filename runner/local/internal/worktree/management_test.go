package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func managementRow(t *testing.T, c *checkout, path string, recoverMissing bool) Info {
	t.Helper()
	rows, err := Inspect(t.Context(), c.root, recoverMissing)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if samePath(row.Path, path) {
			return row
		}
	}
	t.Fatalf("missing %s in %+v", path, rows)
	return Info{}
}

func TestManagementRemove(t *testing.T) {
	ctx := t.Context()
	c := newCheckout(t)
	ref, path := c.provision("managed")
	remove := func() error { return Remove(ctx, c.root, ref, func() error { return nil }) }
	reject := func() {
		t.Helper()
		if err := remove(); err == nil {
			t.Fatal("unexpected removal")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []core.WorkspaceRef{{}, {ID: ref.ID, Version: strings.Repeat("0", 32)}, {ID: ref.ID, Version: ref.Version, NodeID: "remote"}} {
		if err := Remove(ctx, c.root, bad, func() error { return nil }); err == nil {
			t.Fatal(bad)
		}
	}
	for _, flag := range []func(context.Context, string, core.WorkspaceRef, bool) error{SetKept, SetArchived} {
		if err := flag(ctx, c.root, ref, true); err != nil {
			t.Fatal(err)
		}
		row := managementRow(t, c, path, false)
		if !row.Managed || (!row.Kept && !row.Archived) {
			t.Fatal(row)
		}
		reject()
		if err := flag(ctx, c.root, ref, false); err != nil {
			t.Fatal(err)
		}
	}
	gitCmd(t, c.root, "worktree", "lock", path)
	if !managementRow(t, c, path, false).Locked {
		t.Fatal("lock missing")
	}
	reject()
	gitCmd(t, c.root, "worktree", "unlock", path)
	gitCmd(t, path, "update-index", "--assume-unchanged", "tracked.txt")
	reject()
	gitCmd(t, path, "update-index", "--no-assume-unchanged", "tracked.txt")
	for _, name := range []string{"tracked.txt", "new.txt", "ignored.log"} {
		if name == "ignored.log" {
			if err := os.WriteFile(filepath.Join(c.root, ".git", "info", "exclude"), []byte("*.log\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		file := filepath.Join(path, name)
		if err := os.WriteFile(file, []byte("edited\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !managementRow(t, c, path, false).Dirty {
			t.Fatal(name)
		}
		reject()
		if name == "tracked.txt" {
			gitCmd(t, path, "restore", name)
		} else if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	if err := Remove(ctx, c.root, ref, func() error { return os.WriteFile(filepath.Join(path, "late.log"), []byte("late"), 0600) }); err == nil {
		t.Fatal("missed late change")
	}
	if err := os.Remove(filepath.Join(path, "late.log")); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, path, "commit", "--allow-empty", "-m", "result")
	reject()
	gitCmd(t, c.root, "merge", "--ff-only", "qh/managed")
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	gitCmd(t, c.root, "show-ref", "--verify", "refs/heads/qh/managed")
	rows, err := Inspect(ctx, c.root, true)
	if err != nil || len(rows) != 1 || rows[0].State != "main" {
		t.Fatal(rows, err)
	}
}

func TestManagementRecovery(t *testing.T) {
	c := newCheckout(t)
	ctx := t.Context()
	ref, path := c.provision("managed")
	if err := SetArchived(ctx, c.root, ref, true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(c.record(ref.ID)); err != nil {
		t.Fatal(err)
	}
	if row := managementRow(t, c, path, false); row.Managed || row.State != "missing_record" {
		t.Fatal(row)
	}
	if row := managementRow(t, c, path, true); !row.Managed || row.Ref != ref || !row.Archived || row.BaseCommit != c.base {
		t.Fatal(row)
	}
	manual := filepath.Join(t.TempDir(), "manual tree")
	gitCmd(t, c.root, "worktree", "add", "-b", "user", manual)
	if row := managementRow(t, c, manual, false); row.Managed || row.State != "user" {
		t.Fatal(row)
	}
	lookalike := c.workspace("manual")
	gitCmd(t, c.root, "worktree", "add", "-b", "qh/manual", lookalike)
	if row := managementRow(t, c, lookalike, true); row.Managed || row.Problem == "" {
		t.Fatal(row)
	}
	if _, err := os.Stat(c.record("manual")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.record(ref.ID), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if row := managementRow(t, c, path, true); row.Managed || row.State != "invalid" {
		t.Fatal(row)
	}
}
