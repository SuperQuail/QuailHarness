package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Info describes a checkout or a provisioning remnant. Only verified
// registrations have Managed set. State describes identity, independently of Dirty.
type Info struct {
	Ref                                    core.WorkspaceRef
	Path, Branch, BaseCommit, Head, State  string
	Managed, Dirty, Locked, Kept, Archived bool
	Problem                                string
}

func managementRepo(ctx context.Context, root string) (repo, func(), error) {
	r, err := open(ctx, root, true)
	if err != nil {
		return repo{}, nil, err
	}
	release, err := lock(ctx, r.common)
	return r, release, err
}

func (r repo) registrations(ctx context.Context) ([]Info, error) {
	out, err := r.git.run(ctx, r.root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var rows []Info
	for block := range strings.SplitSeq(strings.TrimSuffix(out, "\x00\x00"), "\x00\x00") {
		var row Info
		for line := range strings.SplitSeq(block, "\x00") {
			key, value, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				row.Path = cleanPath(value)
			case "HEAD":
				row.Head = value
			case "branch":
				row.Branch = strings.TrimPrefix(value, "refs/heads/")
			case "locked":
				row.Locked = true
			case "prunable":
				row.Problem = value
				row.State = "missing"
			}
		}
		if !filepath.IsAbs(row.Path) {
			return nil, core.ErrConflict
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Include ignored files for managed trees. The main checkout contains the
// ignored pool itself, so ordinary status is appropriate there.
func (r repo) dirty(ctx context.Context, path string, managed bool) (bool, error) {
	extra, err := r.git.noFilters(ctx, path)
	if err != nil {
		return false, err
	}
	extra = append(extra, "-c", "core.untrackedCache=false", "-c", "core.ignoreStat=false")
	args := []string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none"}
	if managed {
		args = append(args, "--ignored=traditional")
	}
	out, err := r.git.runWith(ctx, path, extra, args...)
	return out != "", err
}

const (
	keepFlag    = ".keep"
	archiveFlag = ".archive"
)

func (r repo) flagPath(ref core.WorkspaceRef, flag string) string {
	return filepath.Join(recordDir(r.common), ref.ID+"."+ref.Version+flag)
}

func (r repo) flagged(ref core.WorkspaceRef, flag string) (bool, error) {
	data, err := readSmallFile(r.flagPath(ref, flag))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if string(data) != ref.Version+"\n" {
		return true, core.ErrConflict
	}
	return true, nil
}

func (r repo) verified(ctx context.Context, ref core.WorkspaceRef) (record, error) {
	if ref.NodeID != "" || validateID(ref.ID) != nil || !versionPattern.MatchString(ref.Version) {
		return record{}, core.ErrDenied
	}
	path, err := r.verify(ctx, ref)
	if err != nil {
		return record{}, err
	}
	rec, err := readRecord(r.common, ref.ID)
	if err != nil || rec.Version != ref.Version || !samePath(rec.Path, path) {
		return record{}, core.ErrConflict
	}
	return rec, nil
}

func Archived(ctx context.Context, root string, ref core.WorkspaceRef) (bool, error) {
	r, release, err := managementRepo(ctx, root)
	if err != nil {
		return false, err
	}
	defer release()
	if _, err := r.verified(ctx, ref); err != nil {
		return false, err
	}
	return r.flagged(ref, archiveFlag)
}

func SetKept(ctx context.Context, root string, ref core.WorkspaceRef, keep bool) error {
	return setFlag(ctx, root, ref, keepFlag, keep)
}

func SetArchived(ctx context.Context, root string, ref core.WorkspaceRef, archived bool) error {
	return setFlag(ctx, root, ref, archiveFlag, archived)
}

func setFlag(ctx context.Context, root string, ref core.WorkspaceRef, flag string, keep bool) error {
	r, release, err := managementRepo(ctx, root)
	if err != nil {
		return err
	}
	defer release()
	if _, err := r.verified(ctx, ref); err != nil {
		return err
	}
	present, err := r.flagged(ref, flag)
	if err != nil || present == keep {
		return err
	}
	path := r.flagPath(ref, flag)
	if keep {
		return writeNew(path, []byte(ref.Version))
	}
	return os.Remove(path)
}

func conflict(reason string) error { return fmt.Errorf("%w: %s", core.ErrConflict, reason) }
