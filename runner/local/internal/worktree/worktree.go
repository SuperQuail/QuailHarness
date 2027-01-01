// Package worktree provisions isolated Git worktrees for parallel subagents.
//
// The package drives the system Git CLI and the Go standard library only. It
// never fetches, never stashes, never deletes a branch and never rewrites the
// caller's index or tracked files: the only writes inside the source checkout
// are the workspace pool (".agents/worktrees/"), and the trusted records Git
// already keeps under its own administration directory.
//
// A workspace is identified by a frozen baseline commit, a safe short name and
// a generation token. Callers hand the generation back as
// core.WorkspaceRef.Version; Resolve re-verifies it against the trusted record
// and against Git's own registrations in both directions, so a stale reference,
// a swapped directory or a hand-edited pointer is refused instead of trusted.
package worktree

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/superquail/quailharness/core"
)

const (
	// poolDir is the workspace pool, relative to the main worktree root.
	poolDir = ".agents/worktrees"

	// poolIgnore ignores every workspace inside the pool, including itself, so
	// provisioning never shows up as a change in the source checkout.
	poolIgnore = "*\n"

	// branchPrefix keeps workspace branches in one recognizable namespace.
	branchPrefix = "qh/"
)

var (
	// idPattern accepts only a safe short name: lowercase ASCII letter first,
	// then lowercase ASCII letters, digits and hyphens, at most 64 characters.
	idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

	// oidPattern accepts a full frozen commit OID: 40 hex digits for SHA-1 and
	// 64 for SHA-256 repositories. Short OIDs and ref names are refused.
	oidPattern = regexp.MustCompile(`^[0-9a-f]{40}(?:[0-9a-f]{24})?$`)

	// versionPattern accepts the generation token issued by Create.
	versionPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Base returns the full commit OID of the HEAD of the checkout at root, pinned
// for the caller to freeze. The OID is re-resolved by Create, so a ref name
// never survives the boundary between planning and provisioning.
func Base(ctx context.Context, root string) (string, error) {
	repository, err := open(ctx, root, false)
	if err != nil {
		return "", err
	}
	oid, err := repository.git.run(ctx, repository.root, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if err != nil {
		return "", fmt.Errorf("%w: %s has no commit at HEAD: %v", core.ErrInvalid, repository.root, err)
	}
	if !oidPattern.MatchString(oid) {
		return "", fmt.Errorf("%w: %s reported an unexpected HEAD identity %q", core.ErrInvalid, repository.root, oid)
	}
	return oid, nil
}

// Create provisions the workspace <root>/.agents/worktrees/<id> on the branch
// qh/<id> at the frozen commit base, and returns the reference that identifies
// it. A duplicate id never takes over an existing directory, branch or foreign
// repository: provisioning fails and leaves whatever is there untouched.
func Create(ctx context.Context, root, id, base string) (core.WorkspaceRef, error) {
	if err := validateID(id); err != nil {
		return core.WorkspaceRef{}, err
	}
	if err := validateBase(base); err != nil {
		return core.WorkspaceRef{}, err
	}
	repository, err := open(ctx, root, true)
	if err != nil {
		return core.WorkspaceRef{}, err
	}
	release, err := lock(ctx, repository.common)
	if err != nil {
		return core.WorkspaceRef{}, err
	}
	defer release()

	// The baseline must already be a commit of this repository: resolving it
	// again keeps a stale or foreign OID from reaching a worktree.
	commit, err := repository.git.run(ctx, repository.root, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil || commit != base {
		return core.WorkspaceRef{}, fmt.Errorf("%w: base %s is not a commit of %s", core.ErrInvalid, base, repository.root)
	}

	pool := filepath.Join(repository.root, filepath.FromSlash(poolDir))
	path := filepath.Join(pool, id)
	branch := branchPrefix + id
	if err := repository.reserve(ctx, id, path, branch); err != nil {
		return core.WorkspaceRef{}, err
	}
	if err := ensurePool(pool); err != nil {
		return core.WorkspaceRef{}, err
	}
	filters, err := repository.git.noFilters(ctx, repository.root)
	if err != nil {
		return core.WorkspaceRef{}, err
	}
	if _, err := repository.git.runWith(ctx, repository.root, filters, "worktree", "add", "-b", branch, path, base); err != nil {
		// Leave everything Git created in place. A failed provisioning never
		// deletes the directory, the branch or any data that was already there.
		return core.WorkspaceRef{}, err
	}

	admin, err := repository.git.path(ctx, path, "--absolute-git-dir")
	if err != nil {
		return core.WorkspaceRef{}, err
	}
	version, err := newVersion()
	if err != nil {
		return core.WorkspaceRef{}, err
	}
	rec := record{ID: id, Version: version, Base: base, Path: path, Branch: branch, Admin: filepath.Base(admin)}
	if err := writeRecord(repository.common, rec); err != nil {
		return core.WorkspaceRef{}, err
	}
	ref := core.WorkspaceRef{ID: id, Version: version}
	// Confirm the freshly written record the same way the caller will later.
	if _, err := repository.verify(ctx, ref); err != nil {
		return core.WorkspaceRef{}, err
	}
	return ref, nil
}

// Resolve returns the verified absolute directory of the workspace named by ref.
// The generation, the baseline, the expected path and Git's own registrations
// must all agree; otherwise the reference is refused and no path is disclosed.
func Resolve(ctx context.Context, root string, ref core.WorkspaceRef) (string, error) {
	if err := validateID(ref.ID); err != nil {
		return "", err
	}
	if !versionPattern.MatchString(ref.Version) {
		return "", fmt.Errorf("%w: workspace %s has a malformed version", core.ErrInvalid, ref.ID)
	}
	if ref.NodeID != "" {
		return "", fmt.Errorf("%w: workspace %s names node %q but local worktrees are never remote", core.ErrInvalid, ref.ID, ref.NodeID)
	}
	repository, err := open(ctx, root, true)
	if err != nil {
		return "", err
	}
	return repository.verify(ctx, ref)
}

// repo is a verified checkout root together with the Git administration
// directory it shares with every worktree of the repository.
type repo struct {
	root   string
	common string
	git    handle
}

// open verifies that root is the root of a Git checkout. With main set, it must
// be the main worktree: a linked worktree is never a provisioning source.
func open(ctx context.Context, root string, main bool) (repo, error) {
	if strings.TrimSpace(root) == "" {
		return repo{}, fmt.Errorf("%w: empty repository root", core.ErrInvalid)
	}
	h, err := newHandle()
	if err != nil {
		return repo{}, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return repo{}, fmt.Errorf("%w: repository root %s: %v", core.ErrInvalid, root, err)
	}
	// The caller's own root may sit behind a link (a temporary directory on
	// some systems does); every path this package derives from it must not.
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return repo{}, fmt.Errorf("%w: repository root %s: %v", core.ErrInvalid, abs, err)
	}
	top, err := h.run(ctx, real, "rev-parse", "--show-toplevel")
	if err != nil {
		return repo{}, fmt.Errorf("%w: %s is not a Git checkout: %v", core.ErrInvalid, abs, err)
	}
	if !samePath(top, real) {
		return repo{}, fmt.Errorf("%w: %s is not the root of a Git checkout", core.ErrInvalid, abs)
	}
	common, err := h.path(ctx, real, "--git-common-dir")
	if err != nil {
		return repo{}, fmt.Errorf("%w: %s has no Git administration directory: %v", core.ErrInvalid, abs, err)
	}
	if main {
		gitDir, err := h.path(ctx, real, "--absolute-git-dir")
		if err != nil {
			return repo{}, fmt.Errorf("%w: %s has no Git directory: %v", core.ErrInvalid, abs, err)
		}
		if !samePath(gitDir, common) {
			return repo{}, fmt.Errorf("%w: %s is a linked worktree, not the main worktree root", core.ErrInvalid, abs)
		}
	}
	return repo{root: real, common: common, git: h}, nil
}

// reserve refuses every case in which provisioning would reuse data it did not
// create: an existing directory (a hand-made or foreign one), an existing
// trusted record, an existing branch or a stale registration Git still keeps.
func (r repo) reserve(ctx context.Context, id, path, branch string) error {
	conflict := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", core.ErrConflict, fmt.Sprintf(format, args...))
	}
	if _, err := os.Lstat(path); err == nil {
		return conflict("workspace directory %s already exists", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("worktree: workspace directory %s: %w", path, err)
	}
	if _, err := os.Lstat(recordPath(r.common, id)); err == nil {
		return conflict("workspace %s already has a trusted record", id)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("worktree: trusted record %s: %w", id, err)
	}
	taken, err := r.git.exists(ctx, r.root, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if taken {
		return conflict("branch %s already exists", branch)
	}
	registered, err := r.registered(ctx, path)
	if err != nil {
		return err
	}
	if registered {
		return conflict("Git still registers a worktree at %s", path)
	}
	return nil
}

// registered reports whether Git already lists a worktree at path. A registered
// but missing worktree is still a registration: it is reported as a conflict
// rather than pruned, because pruning would discard somebody's metadata.
func (r repo) registered(ctx context.Context, path string) (bool, error) {
	out, err := r.git.run(ctx, r.root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	for line := range strings.SplitSeq(out, "\x00") {
		value, ok := strings.CutPrefix(line, "worktree ")
		if ok && samePath(cleanPath(value), path) {
			return true, nil
		}
	}
	return false, nil
}

// verify is the single gate Resolve and Create both pass: the trusted record,
// the filesystem layout and Git's own registrations must agree.
func (r repo) verify(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	rec, err := readRecord(r.common, ref.ID)
	if err != nil {
		return "", err
	}
	if rec.Version != ref.Version {
		return "", fmt.Errorf("%w: workspace %s belongs to another generation", core.ErrConflict, ref.ID)
	}
	pool := filepath.Join(r.root, filepath.FromSlash(poolDir))
	path := filepath.Join(pool, ref.ID)
	if !samePath(rec.Path, path) {
		return "", fmt.Errorf("%w: workspace %s is recorded at %s instead of %s", core.ErrConflict, ref.ID, rec.Path, path)
	}
	admin := filepath.Join(r.common, "worktrees", rec.Admin)
	if err := r.checkRegistration(ctx, path, admin, rec); err != nil {
		return "", err
	}
	return path, nil
}

// checkRegistration confirms that the pool, the workspace, Git's worktree
// administration directory and the branch all describe the same workspace.
func (r repo) checkRegistration(ctx context.Context, path, admin string, rec record) error {
	conflict := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", core.ErrConflict, fmt.Sprintf(format, args...))
	}
	// Neither the pool nor the workspace may be reached through a link, so a
	// swapped link cannot redirect the workspace at a different tree.
	if err := linkFree(r.root, poolDir, rec.ID); err != nil {
		return err
	}
	if !samePath(filepath.Dir(filepath.Clean(admin)), filepath.Join(r.common, "worktrees")) {
		return conflict("workspace %s records a Git directory outside this repository", rec.ID)
	}
	if err := checkTrustedDir(admin); err != nil {
		return conflict("workspace %s lost its Git directory %s", rec.ID, admin)
	}
	marker, err := readSmallFile(filepath.Join(admin, generationFile))
	if err != nil || string(marker) != rec.Version+"\n"+rec.Base+"\n" {
		return conflict("workspace %s no longer has its original Git registration", rec.ID)
	}
	// The workspace points at the administration directory ...
	target, err := gitdirPointer(filepath.Join(path, ".git"), path, true)
	if err != nil {
		return err
	}
	if !samePath(target, admin) {
		return conflict("workspace %s points at Git directory %s", rec.ID, target)
	}
	// ... and the administration directory points back at the workspace.
	back, err := gitdirPointer(filepath.Join(admin, "gitdir"), admin, false)
	if err != nil {
		return err
	}
	if !samePath(back, filepath.Join(path, ".git")) {
		return conflict("Git registers %s for workspace %s", back, rec.ID)
	}
	data, err := readSmallFile(filepath.Join(admin, "commondir"))
	if err != nil {
		return conflict("workspace %s lost its shared Git directory", rec.ID)
	}
	shared := cleanPath(strings.TrimSpace(string(data)))
	if !filepath.IsAbs(shared) {
		shared = filepath.Join(admin, shared)
	}
	if !samePath(shared, r.common) {
		return conflict("workspace %s belongs to repository %s", rec.ID, shared)
	}
	// Finally confirm from inside the workspace that Git resolves it to the
	// expected branch and administration directories.
	top, err := r.git.run(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil || !samePath(top, path) {
		return conflict("workspace %s is not the root of its own checkout", rec.ID)
	}
	got, err := r.git.path(ctx, path, "--absolute-git-dir")
	if err != nil || !samePath(got, admin) {
		return conflict("workspace %s resolves to Git directory %s", rec.ID, got)
	}
	common, err := r.git.path(ctx, path, "--git-common-dir")
	if err != nil || !samePath(common, r.common) {
		return conflict("workspace %s resolves to repository %s", rec.ID, common)
	}
	head, err := r.git.run(ctx, path, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || head != "refs/heads/"+rec.Branch {
		return conflict("workspace %s is no longer on branch %s", rec.ID, rec.Branch)
	}
	branch, err := r.git.exists(ctx, r.root, "rev-parse", "--verify", "--quiet", "refs/heads/"+rec.Branch)
	if err != nil {
		return err
	}
	if !branch {
		return conflict("workspace %s lost branch %s", rec.ID, rec.Branch)
	}
	base, err := r.git.exists(ctx, r.root, "rev-parse", "--verify", "--quiet", rec.Base+"^{commit}")
	if err != nil {
		return err
	}
	if !base {
		return conflict("workspace %s lost its baseline %s", rec.ID, rec.Base)
	}
	return nil
}

// gitdirPointer reads a Git pointer file and resolves the path it names. The
// workspace's ".git" file names its administration directory behind a "gitdir:"
// prefix; the administration directory's own "gitdir" file holds a bare path.
func gitdirPointer(file, base string, prefix bool) (string, error) {
	data, err := readSmallFile(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: %s is missing", core.ErrConflict, file)
		}
		return "", fmt.Errorf("%w: %s", core.ErrConflict, err)
	}
	value := strings.TrimSpace(string(data))
	if prefix {
		trimmed, ok := strings.CutPrefix(value, "gitdir:")
		if !ok {
			return "", fmt.Errorf("%w: %s is not a Git pointer", core.ErrConflict, file)
		}
		value = strings.TrimSpace(trimmed)
	}
	if value == "" || strings.ContainsAny(value, "\r\n") {
		return "", fmt.Errorf("%w: %s has a malformed Git pointer", core.ErrConflict, file)
	}
	target := cleanPath(value)
	if !filepath.IsAbs(target) {
		target = filepath.Join(base, target)
	}
	return target, nil
}

// linkFree walks the pool components under root and refuses any component that
// is a link, a reparse point or otherwise resolved somewhere else.
func linkFree(root, dir, id string) error {
	parts := append(strings.Split(dir, "/"), id)
	current := root
	for _, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return fmt.Errorf("%w: %s is unavailable", core.ErrConflict, current)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s is a link", core.ErrConflict, current)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: %s is not a directory", core.ErrConflict, current)
		}
		real, err := filepath.EvalSymlinks(current)
		if err != nil || !samePath(real, current) {
			return fmt.Errorf("%w: %s resolves elsewhere", core.ErrConflict, current)
		}
	}
	return nil
}

// ensurePool creates the workspace pool and, only when it is new, writes the
// standalone ignore file that keeps every workspace out of the source checkout.
// An existing pool keeps whatever ignore rules its owner chose.
func ensurePool(pool string) error {
	agents := filepath.Dir(pool)
	if err := trustedDir(filepath.Dir(agents), agents); err != nil {
		return err
	}
	if err := os.Mkdir(pool, 0o700); errors.Is(err, fs.ErrExist) {
		return checkTrustedDir(pool)
	} else if err != nil {
		return fmt.Errorf("worktree: workspace pool %s: %w", pool, err)
	}
	if err := checkTrustedDir(pool); err != nil {
		return err
	}
	ignore := filepath.Join(pool, ".gitignore")
	handle, err := os.OpenFile(ignore, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = handle.WriteString(poolIgnore)
	return errors.Join(err, handle.Close())
}

func validateID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%w: workspace id %q is not a safe short name", core.ErrInvalid, id)
	}
	return nil
}

func validateBase(base string) error {
	if !oidPattern.MatchString(base) {
		return fmt.Errorf("%w: baseline %q is not a full commit OID", core.ErrInvalid, base)
	}
	return nil
}

// newVersion issues the generation token that identifies one provisioning of a
// workspace. Re-provisioning the same id can never reproduce an old token.
func newVersion() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("worktree: generation token: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// cleanPath normalizes a Git-reported path for the current platform.
func cleanPath(path string) string {
	return filepath.Clean(filepath.FromSlash(path))
}

// samePath compares two paths, tolerating the case-insensitive filesystems of
// Windows while still requiring the same spelling everywhere else.
func samePath(a, b string) bool {
	a, b = cleanPath(a), cleanPath(b)
	if a == b {
		return true
	}
	return runtime.GOOS == "windows" && strings.EqualFold(a, b)
}
