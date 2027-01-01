package local

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/checkpoint"
	"github.com/superquail/quailharness/runner/local/internal/gitstate"
	"github.com/superquail/quailharness/runner/local/internal/workspacelock"
)

func stateKey(parts ...any) string {
	b, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func checkpointInside(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}

// Resolve existing ancestors before creating anything, including through links.
func statePath(root, name string) (string, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	if checkpointInside(root, abs) {
		return "", core.ErrDenied
	}
	ancestor := abs
	for {
		_, err = os.Lstat(ancestor)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(ancestor) == ancestor {
			return "", err
		}
		ancestor = filepath.Dir(ancestor)
	}
	real, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", err
	}
	rest, err := filepath.Rel(ancestor, abs)
	if err != nil {
		return "", err
	}
	path := filepath.Join(real, rest)
	if checkpointInside(root, path) {
		return "", core.ErrDenied
	}
	if err = os.MkdirAll(path, 0700); err != nil {
		return "", err
	}
	return path, nil
}

func privateDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() || runtime.GOOS != "windows" && fi.Mode().Perm()&0077 != 0 {
		return core.ErrDenied
	}
	return nil
}

func (r *Runner) initState() error {
	dir, err := statePath(r.cfg.Root, r.cfg.StateDir)
	if err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || os.SameFile(info, r.identity) {
		return core.ErrDenied
	}
	r.cfg.StateDir = dir
	r.stateInfo = info
	id, err := workspacelock.Identity(r.cfg.Root)
	if err != nil {
		return err
	}
	parent := filepath.Join(dir, "checkpoints")
	if checkpointInside(parent, r.cfg.Root) {
		return core.ErrDenied
	}
	if err = privateDir(parent); err != nil {
		return err
	}
	r.storeDir = filepath.Join(parent, stateKey(r.cfg.Root, id))
	if err = privateDir(r.storeDir); err != nil {
		return err
	}
	r.storeInfo, err = os.Lstat(r.storeDir)
	return err
}

func (r *Runner) store() (*checkpoint.Store, error) {
	if r.cfg.StateDir == "" {
		return nil, core.ErrUnsupported
	}
	if _, err := r.base.directory("."); err != nil {
		return nil, err
	}
	info, err := os.Lstat(r.cfg.StateDir)
	if err != nil || !os.SameFile(r.stateInfo, info) {
		return nil, core.ErrDenied
	}
	real, err := filepath.EvalSymlinks(r.storeDir)
	if err != nil || real != r.storeDir {
		return nil, core.ErrDenied
	}
	info, err = os.Lstat(real)
	if err != nil || !os.SameFile(info, r.storeInfo) {
		return nil, core.ErrDenied
	}
	return checkpoint.Open(r.storeDir)
}

func (r *Runner) workspacePath(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	if ref == (core.WorkspaceRef{}) {
		return r.base.directory(".")
	}
	return r.base.WorkspaceRoot(ctx, ref)
}

func (r *Runner) writable(ctx context.Context, ref core.WorkspaceRef) error {
	if ref != (core.WorkspaceRef{}) && r.cfg.Worktrees {
		archived, err := r.base.WorktreeArchived(ctx, ref)
		if err != nil {
			return err
		}
		if archived {
			return core.ErrDenied
		}
	}
	return ctx.Err()
}

type checkpointView struct {
	*checkpoint.Store
	root, history string
	release       func()
	policy        CheckpointPolicy
}

func (r *Runner) lockDirectory(root string) (func(), string, error) {
	id, err := workspacelock.Identity(root)
	if err != nil {
		return nil, "", err
	}
	dir := filepath.Dir(r.storeDir)
	service, err := workspacelock.Try(filepath.Join(dir, "services-"+id))
	if err != nil {
		return nil, "", err
	}
	release, err := workspacelock.Try(filepath.Join(dir, "write-"+id))
	if err != nil {
		service()
		return nil, "", err
	}
	return func() { release(); service() }, id, nil
}

func (r *Runner) checkpointView(ctx context.Context, ref core.WorkspaceRef, write bool) (*checkpointView, error) {
	return r.openCheckpointView(ctx, ref, write, r.lockDirectory)
}

func (r *Runner) openCheckpointView(ctx context.Context, ref core.WorkspaceRef, write bool, lock func(string) (func(), string, error)) (*checkpointView, error) {
	s, err := r.store()
	if err != nil {
		return nil, err
	}
	root, err := r.workspacePath(ctx, ref)
	if err != nil {
		return nil, err
	}
	release, id, err := lock(root)
	if err != nil {
		return nil, err
	}
	if write {
		err = r.writable(ctx, ref)
	}
	if err == nil {
		var actual string
		actual, err = r.workspacePath(ctx, ref)
		if err == nil && actual != root {
			err = core.ErrDenied
		}
	}
	if err != nil {
		release()
		return nil, err
	}
	return &checkpointView{s, root, filepath.Join(r.storeDir, "history-"+stateKey(ref, id)), release, r.cfg.Checkpoints}, nil
}

func (v *checkpointView) options(ctx context.Context) (checkpoint.Options, error) {
	opts := checkpoint.Options{Exclude: []string{".git", ".agents/worktrees"}}
	entries, err := os.ReadDir(v.root)
	if err != nil {
		return opts, err
	}
	for _, entry := range entries {
		if strings.HasPrefix(strings.ToLower(entry.Name()), ".quail-") {
			opts.Exclude = append(opts.Exclude, entry.Name())
		}
	}
	if !v.policy.IncludeGitIgnored {
		opts.Ignored, err = gitstate.IgnoredUntracked(ctx, v.root)
	}
	return opts, err
}
