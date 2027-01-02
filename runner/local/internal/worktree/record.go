package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

const (
	// recordDirName holds this package's trusted records inside the Git common
	// directory, next to Git's own administration files and outside the source
	// checkout, so a workspace cannot rewrite its own identity.
	recordDirName  = "qh-worktrees"
	generationFile = "qh-generation"

	// maxRecordBytes bounds every read of a record or a Git pointer file.
	maxRecordBytes = 4096
)

// A timeout never implies that another writer's lock is safe to remove.
var lockTimeout = 60 * time.Second

// The repository record survives removal. A second generation marker inside
// Git's per-checkout administration directory disappears with that checkout.
type record struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Base    string `json:"base"`
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	Admin   string `json:"admin"`
}

func recordDir(common string) string {
	return filepath.Join(common, recordDirName)
}

func recordPath(common, id string) string {
	return filepath.Join(recordDir(common), id+".json")
}

// writeRecord publishes a new record. It never replaces an existing one: a
// duplicate workspace must not silently take over another generation.
func writeRecord(common string, rec record) error {
	dir := recordDir(common)
	if err := trustedDir(common, dir); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("worktree: record %s: %w", rec.ID, err)
	}
	if !validAdminName(rec.Admin) {
		return core.ErrConflict
	}
	admin := filepath.Join(common, "worktrees", rec.Admin)
	if err := checkTrustedDir(admin); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(admin, generationFile), []byte(rec.Version+"\n"+rec.Base)); err != nil {
		return err
	}
	return writeNew(recordPath(common, rec.ID), data)
}

func writeNew(file string, data []byte) error {
	handle, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: workspace metadata already exists", core.ErrConflict)
	}
	if err != nil {
		return err
	}
	_, err = handle.Write(append(data, '\n'))
	return errors.Join(err, handle.Close())
}

// readRecord loads and structurally validates a record. Every field is treated
// as untrusted input: the file decides the expected identity, so a hand-edited
// record must fail closed rather than redirect a workspace.
func readRecord(common, id string) (record, error) {
	dir := recordDir(common)
	if err := checkTrustedDir(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return record{}, fmt.Errorf("%w: workspace %s is not provisioned in this repository", core.ErrInvalid, id)
		}
		return record{}, err
	}
	data, err := readSmallFile(recordPath(common, id))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return record{}, fmt.Errorf("%w: workspace %s is not provisioned in this repository", core.ErrInvalid, id)
		}
		return record{}, err
	}
	var rec record
	if err := json.Unmarshal(data, &rec); err != nil {
		return record{}, fmt.Errorf("%w: workspace %s has an unreadable trusted record", core.ErrConflict, id)
	}
	if rec.ID != id {
		return record{}, fmt.Errorf("%w: trusted record names workspace %q instead of %q", core.ErrConflict, rec.ID, id)
	}
	if !versionPattern.MatchString(rec.Version) {
		return record{}, fmt.Errorf("%w: workspace %s has a malformed generation", core.ErrConflict, id)
	}
	if !oidPattern.MatchString(rec.Base) {
		return record{}, fmt.Errorf("%w: workspace %s has a malformed baseline", core.ErrConflict, id)
	}
	if rec.Branch != branchPrefix+id {
		return record{}, fmt.Errorf("%w: workspace %s records branch %q", core.ErrConflict, id, rec.Branch)
	}
	if !validAdminName(rec.Admin) {
		return record{}, fmt.Errorf("%w: workspace %s records a malformed Git directory", core.ErrConflict, id)
	}
	if !filepath.IsAbs(rec.Path) || filepath.Clean(rec.Path) != rec.Path {
		return record{}, fmt.Errorf("%w: workspace %s records a relative or unclean path", core.ErrConflict, id)
	}
	return rec, nil
}

// validAdminName accepts only a single path element, so a recorded name can
// never point outside the repository's own worktree administration directory.
func validAdminName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\:`) {
		return false
	}
	return filepath.Base(name) == name
}

// readSmallFile reads a bounded regular file without following a link.
func readSmallFile(name string) ([]byte, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s is a link", core.ErrConflict, name)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", core.ErrConflict, name)
	}
	handle, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	data, err := io.ReadAll(io.LimitReader(handle, maxRecordBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRecordBytes {
		return nil, fmt.Errorf("%w: %s is too large for a trusted record", core.ErrConflict, name)
	}
	return data, nil
}

// trustedDir creates a directory inside the Git administration area, refusing
// to follow a link that already occupies the path.
func trustedDir(parent, dir string) error {
	if !samePath(filepath.Dir(filepath.Clean(dir)), parent) {
		return fmt.Errorf("%w: %s is outside the Git administration directory", core.ErrConflict, dir)
	}
	if err := checkTrustedDir(dir); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// The first two creators can reach this point before either owns the lock.
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("worktree: %s: %w", dir, err)
	}
	return checkTrustedDir(dir)
}

// checkTrustedDir verifies an existing administration directory is a real one.
func checkTrustedDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: %s is not a plain directory", core.ErrConflict, dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || !samePath(real, dir) {
		return fmt.Errorf("%w: %s resolves elsewhere", core.ErrConflict, dir)
	}
	return nil
}

// lock serializes provisioning inside one repository, both across goroutines in
// this process and across processes sharing the repository.
func lock(ctx context.Context, common string) (func(), error) {
	dir := recordDir(common)
	if err := trustedDir(common, dir); err != nil {
		return nil, err
	}
	file := filepath.Join(dir, ".lock")
	deadline := time.NewTimer(lockTimeout)
	defer deadline.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		handle, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			// Keep the handle open to distinguish a replacement, even when a
			// different operation in this process owns the new lock.
			fmt.Fprintf(handle, "%d\n", os.Getpid())
			return func() {
				owner, statErr := handle.Stat()
				current, pathErr := os.Lstat(file)
				handle.Close()
				if statErr == nil && pathErr == nil && os.SameFile(owner, current) {
					os.Remove(file)
				}
			}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("worktree: repository lock: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("%w: another writer holds the worktree lock of %s", core.ErrConflict, common)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
