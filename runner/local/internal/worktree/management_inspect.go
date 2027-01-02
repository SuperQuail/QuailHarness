package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Inspect reconciles Git's registrations, the pool and the trusted records.
// Unverified entries are diagnostic only, even if the path and branch look right.
func Inspect(ctx context.Context, root string, recoverMissing bool) ([]Info, error) {
	r, release, err := managementRepo(ctx, root)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := r.registrations(ctx)
	if err != nil {
		return nil, err
	}
	pool := filepath.Join(r.root, poolDir)
	seen := make(map[string]bool)
	for i := range rows {
		row := &rows[i]
		id := filepath.Base(row.Path)
		switch {
		case samePath(row.Path, r.root):
			row.State = "main"
		case samePath(filepath.Dir(row.Path), pool) && validateID(id) == nil:
			seen[id] = true
			if err := r.inspectManaged(ctx, row, id, recoverMissing); err != nil {
				row.Problem = err.Error()
				continue
			}
		default:
			if row.State == "missing" {
				continue
			}
			row.State = "user"
			// Never run status in a foreign repository at a stale registration.
			if err := checkTrustedDir(row.Path); err != nil {
				row.State = "missing"
				row.Problem = err.Error()
				continue
			}
			other, err := open(ctx, row.Path, false)
			if err != nil || !samePath(other.common, r.common) {
				row.State = "invalid"
				row.Problem = "registration does not match this repository"
				continue
			}
		}
		row.Dirty, err = r.dirty(ctx, row.Path, row.Managed)
		if err != nil {
			row.Problem = err.Error()
		}
	}
	records, err := os.ReadDir(recordDir(r.common))
	if err != nil {
		return nil, err
	}
	for _, entry := range records {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || validateID(id) != nil || seen[id] {
			continue
		}
		seen[id] = true
		row := Info{Path: filepath.Join(pool, id), State: "missing", Problem: "missing Git registration"}
		rec, err := readRecord(r.common, id)
		if err != nil {
			row.State = "invalid"
			row.Problem = err.Error()
		} else {
			row.Ref = core.WorkspaceRef{ID: id, Version: rec.Version}
			row.BaseCommit = rec.Base
			row.Branch = rec.Branch
			if removed, err := r.flagged(row.Ref, ".removed"); err == nil && removed {
				if _, err := os.Lstat(row.Path); errors.Is(err, os.ErrNotExist) {
					continue
				}
			}
			row.Kept, _ = r.flagged(row.Ref, keepFlag)
			row.Archived, _ = r.flagged(row.Ref, archiveFlag)
		}
		rows = append(rows, row)
	}
	if err := checkTrustedDir(pool); err == nil {
		entries, err := os.ReadDir(pool)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			id := entry.Name()
			if seen[id] || validateID(id) != nil {
				continue
			}
			rows = append(rows, Info{Path: filepath.Join(pool, id), State: "unregistered", Problem: "pool entry has no Git registration or trusted record"})
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (r repo) inspectManaged(ctx context.Context, row *Info, id string, recoverMissing bool) error {
	row.State = "invalid"
	if _, err := os.Lstat(recordPath(r.common, id)); errors.Is(err, os.ErrNotExist) {
		row.State = "missing_record"
		if !recoverMissing {
			return conflict("no trusted workspace record")
		}
		if err := r.restoreRecord(ctx, *row, id); err != nil {
			return err
		}
	}
	rec, err := readRecord(r.common, id)
	if err != nil {
		return err
	}
	row.Ref = core.WorkspaceRef{ID: id, Version: rec.Version}
	row.BaseCommit = rec.Base
	row.Kept, err = r.flagged(row.Ref, keepFlag)
	if err != nil {
		return err
	}
	row.Archived, err = r.flagged(row.Ref, archiveFlag)
	if err != nil {
		return err
	}
	if _, err := r.verify(ctx, row.Ref); err != nil {
		if _, statErr := os.Lstat(row.Path); errors.Is(statErr, os.ErrNotExist) {
			row.State = "missing"
		}
		return err
	}
	if row.Branch != rec.Branch || !oidPattern.MatchString(row.Head) || row.Problem != "" {
		return core.ErrConflict
	}
	row.Managed = true
	row.State = "managed"
	return nil
}

// Create writes the generation marker before publishing the JSON record.
// Recover only this interruption window, never invent a version or a base.
func (r repo) restoreRecord(ctx context.Context, row Info, id string) error {
	if row.Branch != branchPrefix+id || row.Problem != "" || !oidPattern.MatchString(row.Head) {
		return core.ErrConflict
	}
	if err := linkFree(r.root, poolDir, id); err != nil {
		return err
	}
	admin, err := gitdirPointer(filepath.Join(row.Path, ".git"), row.Path, true)
	if err != nil {
		return err
	}
	if !samePath(filepath.Dir(admin), filepath.Join(r.common, "worktrees")) || !validAdminName(filepath.Base(admin)) {
		return core.ErrConflict
	}
	if err := checkTrustedDir(admin); err != nil {
		return err
	}
	data, err := readSmallFile(filepath.Join(admin, generationFile))
	if err != nil {
		return err
	}
	version, base, _ := strings.Cut(strings.TrimSuffix(string(data), "\n"), "\n")
	if !versionPattern.MatchString(version) || validateBase(base) != nil {
		return core.ErrConflict
	}
	rec := record{ID: id, Version: version, Base: base, Path: row.Path, Branch: row.Branch, Admin: filepath.Base(admin)}
	if err := r.checkRegistration(ctx, row.Path, admin, rec); err != nil {
		return err
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeNew(recordPath(r.common, id), encoded)
}
