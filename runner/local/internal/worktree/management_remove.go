package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Remove keeps the branch and trusted generation history. Never force, prune,
// or fall back to recursive filesystem deletion when Git refuses removal.
func Remove(ctx context.Context, root string, ref core.WorkspaceRef, releaseView func() error) error {
	r, release, err := managementRepo(ctx, root)
	if err != nil {
		return err
	}
	defer release()
	rec, head, err := r.removable(ctx, ref)
	if err != nil {
		return err
	}
	original, err := os.Lstat(rec.Path)
	if err != nil {
		return err
	}
	if err := releaseView(); err != nil {
		return err
	}
	extra, err := r.git.noFilters(ctx, rec.Path)
	if err != nil {
		return err
	}
	again, current, err := r.removable(ctx, ref)
	if err != nil {
		return err
	}
	now, err := os.Lstat(rec.Path)
	if err != nil || !os.SameFile(original, now) || again != rec || current != head {
		return conflict("worktree changed during removal checks")
	}
	if _, err := r.git.runWith(ctx, r.root, extra, "worktree", "remove", "--", rec.Path); err != nil {
		return err
	}
	// Keep the record for stale-reference checks. An interrupted operation with
	// no completion marker remains visible for manual reconciliation.
	return writeNew(r.flagPath(ref, ".removed"), []byte(ref.Version))
}

func (r repo) removable(ctx context.Context, ref core.WorkspaceRef) (record, string, error) {
	rec, err := r.verified(ctx, ref)
	if err != nil {
		return record{}, "", err
	}
	for _, flag := range []string{keepFlag, archiveFlag, ".removed"} {
		set, err := r.flagged(ref, flag)
		if err != nil {
			return record{}, "", err
		}
		if set {
			return record{}, "", conflict("workspace protected by " + flag)
		}
	}
	admin := filepath.Join(r.common, "worktrees", rec.Admin)
	for _, name := range []string{"locked", "index.lock", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer", "BISECT_LOG"} {
		if _, err := os.Lstat(filepath.Join(admin, name)); !errors.Is(err, os.ErrNotExist) {
			return record{}, "", conflict("workspace locked or Git operation in progress: " + name)
		}
	}
	rows, err := r.registrations(ctx)
	if err != nil {
		return record{}, "", err
	}
	var head string
	for _, row := range rows {
		if samePath(row.Path, rec.Path) {
			if head != "" || row.Locked || row.Problem != "" || row.Branch != rec.Branch || !oidPattern.MatchString(row.Head) {
				return record{}, "", conflict("ambiguous or locked worktree")
			}
			head = row.Head
		} else if rel, err := filepath.Rel(rec.Path, row.Path); err == nil && filepath.IsLocal(rel) {
			return record{}, "", conflict("nested worktree")
		}
	}
	if head == "" {
		return record{}, "", conflict("missing worktree registration")
	}
	if head != rec.Base {
		merged, err := r.git.exists(ctx, r.root, "merge-base", "--is-ancestor", head, "HEAD")
		if err != nil {
			return record{}, "", err
		}
		if !merged {
			return record{}, "", conflict("workspace commits have not been merged into main checkout")
		}
	}
	// Status can silently skip assume-unchanged and skip-worktree entries.
	index, err := r.git.run(ctx, rec.Path, "ls-files", "-v", "-z", "--stage")
	if err != nil {
		return record{}, "", err
	}
	for entry := range strings.SplitSeq(index, "\x00") {
		if entry != "" && (!strings.HasPrefix(entry, "H ") || strings.HasPrefix(entry, "H 160000 ")) {
			return record{}, "", conflict("unsafe index flags or submodule")
		}
	}
	dirty, err := r.dirty(ctx, rec.Path, true)
	if err != nil {
		return record{}, "", err
	}
	if dirty {
		return record{}, "", conflict("workspace has modified, untracked or ignored files")
	}
	return rec, head, nil
}
