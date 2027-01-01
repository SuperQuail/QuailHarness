package local

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/workspacelock"
)

const copyPrefix = "snapshot:"

var (
	copyID   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	copyBase = regexp.MustCompile(`^snapshot:[0-9a-f]{64}$`)
)

// Only the leaf directory is granted to the sandbox. The registration is
// outside it, and the caller's durable version pins the entire registration.
type copyRecord struct {
	ID, Base, Nonce          string
	Source, Path             string
	SourceIdentity, Identity string
}

func copyVersion(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func copyDirectory(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, core.ErrDenied
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return nil, core.ErrDenied
	}
	return info, nil
}

func (r *Runner) copySlot(id string, create bool) (*os.Root, error) {
	if !copyID.MatchString(id) || !filepath.IsLocal(id) {
		return nil, core.ErrInvalid
	}
	state := r.cfg.StateDir
	if checkpointInside(filepath.Join(state, "copies"), r.cfg.Root) || checkpointInside(r.cfg.Root, state) {
		return nil, core.ErrDenied
	}
	info, err := copyDirectory(state)
	if err != nil || !os.SameFile(info, r.stateInfo) {
		return nil, core.ErrDenied
	}
	parent, err := os.OpenRoot(state)
	if err != nil {
		return nil, err
	}
	pinnedState, err := parent.Stat(".")
	if err != nil || !os.SameFile(pinnedState, info) {
		parent.Close()
		return nil, core.ErrDenied
	}
	for i, part := range []string{"copies", id} {
		state = filepath.Join(state, part)
		if create {
			err = parent.Mkdir(part, 0700)
			if err != nil && !(i == 0 && errors.Is(err, os.ErrExist)) {
				parent.Close()
				return nil, err
			}
		}
		info, err = copyDirectory(state)
		if err != nil {
			parent.Close()
			return nil, err
		}
		child, err := parent.OpenRoot(part)
		parent.Close()
		if err != nil {
			return nil, err
		}
		pinned, err := child.Stat(".")
		if err != nil || !os.SameFile(info, pinned) {
			child.Close()
			return nil, core.ErrDenied
		}
		parent = child
	}
	return parent, nil
}

func (r *Runner) createCopy(ctx context.Context, id, base string) (core.WorkspaceRef, error) {
	var zero core.WorkspaceRef
	if !copyBase.MatchString(base) {
		return zero, core.ErrInvalid
	}
	// Exclusive reservation across runners. Never reuse or recursively clean a
	// failed slot: it may have been replaced since the failure.
	slot, err := r.copySlot(id, true)
	if err != nil {
		return zero, err
	}
	defer slot.Close()
	if err = slot.Mkdir("root", 0700); err != nil {
		return zero, err
	}
	path := filepath.Join(slot.Name(), "root")
	pinned, err := slot.OpenRoot("root")
	if err != nil {
		return zero, err
	}
	defer pinned.Close()
	info, err := pinned.Stat(".")
	if err != nil {
		return zero, err
	}
	current, err := copyDirectory(path)
	if err != nil || !os.SameFile(info, current) {
		return zero, core.ErrDenied
	}
	rec := copyRecord{ID: id, Base: base, Nonce: rand.Text(), Source: r.cfg.Root, Path: path}
	rec.SourceIdentity, err = workspacelock.Identity(rec.Source)
	if err != nil {
		return zero, err
	}
	rec.Identity, err = workspacelock.Identity(path)
	if err != nil {
		return zero, err
	}
	if err = r.MaterializeCheckpoint(ctx, strings.TrimPrefix(base, copyPrefix), path); err != nil {
		return zero, err
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return zero, err
	}
	f, err := slot.OpenFile("record.json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return zero, err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return zero, err
	}
	ref := core.WorkspaceRef{ID: id, Version: copyVersion(data)}
	if _, _, err = r.resolveCopy(ref); err != nil {
		return zero, err
	}
	return ref, nil
}

func (r *Runner) resolveCopy(ref core.WorkspaceRef) (string, os.FileInfo, error) {
	if ref.NodeID != "" || len(ref.Version) != 64 {
		return "", nil, core.ErrDenied
	}
	slot, err := r.copySlot(ref.ID, false)
	if err != nil {
		return "", nil, err
	}
	defer slot.Close()
	fi, err := slot.Lstat("record.json")
	if err != nil || !fi.Mode().IsRegular() {
		return "", nil, core.ErrDenied
	}
	f, err := slot.Open("record.json")
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(fi, opened) {
		return "", nil, core.ErrDenied
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	var rec copyRecord
	path := filepath.Join(slot.Name(), "root")
	if err != nil || copyVersion(data) != ref.Version || json.Unmarshal(data, &rec) != nil || rec.ID != ref.ID || rec.Path != path || rec.Source != r.cfg.Root || !copyBase.MatchString(rec.Base) || rec.Nonce == "" {
		return "", nil, core.ErrDenied
	}
	source, err := workspacelock.Identity(r.cfg.Root)
	if err != nil || source != rec.SourceIdentity {
		return "", nil, core.ErrDenied
	}
	info, err := copyDirectory(path)
	if err != nil {
		return "", nil, err
	}
	identity, err := workspacelock.Identity(path)
	if err != nil || identity != rec.Identity {
		return "", nil, core.ErrDenied
	}
	return path, info, nil
}
