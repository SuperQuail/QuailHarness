package local

import (
	"context"
	"slices"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/startuptrace"
	"github.com/superquail/quailharness/runner/local/internal/gitstate"
)

// GitChange is one repository-relative path in one layer of a workspace state.
// Status is one of "added", "modified", "deleted" or "typechange"; a path that
// changed in both layers appears in both lists with its own status.
type GitChange struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// GitStatus is the Git state of one workspace, read without writing anything.
// A workspace whose branch has no commit yet reports an empty Head, and a
// workspace that is not the root of a Git checkout is an error rather than an
// empty answer.
type GitStatus struct {
	// Root is the checkout root the answer describes.
	Root string `json:"root"`
	// Head is the full commit OID of HEAD, empty before the first commit.
	Head string `json:"head"`
	// Branch is the short branch name, empty when HEAD is detached.
	Branch   string `json:"branch"`
	Detached bool   `json:"detached"`
	// Staged holds the HEAD-to-index changes, Unstaged the index-to-working-file
	// changes. The two layers are reported separately and never merged.
	Staged   []GitChange `json:"staged"`
	Unstaged []GitChange `json:"unstaged"`
	// Untracked lists unignored files Git does not track yet, without the
	// product's own workspace pool and Git's administration directory.
	Untracked []string `json:"untracked"`
	// Conflicts lists unmerged paths; capture and replay refuse while any exist.
	Conflicts []string `json:"conflicts,omitempty"`
	// Clean reports whether the workspace has no staged, unstaged, untracked or
	// conflicted path at all.
	Clean bool `json:"clean"`
}

// GitDiffOptions selects the two sides of a diff and the paths it covers.
type GitDiffOptions struct {
	// Staged compares the index instead of the working files. Without Base this
	// is the staged layer (index against HEAD), with Base it is the index
	// against that commit.
	Staged bool `json:"staged"`
	// Base pins the comparison to a commit, tag, branch or full OID. Without it
	// the left side is the index (Staged) or HEAD.
	Base string `json:"base"`
	// Paths limits the diff to these workspace-relative paths. Paths are matched
	// literally, never as patterns, and paths inside Git's own administration
	// directory or the workspace pool are refused.
	Paths []string `json:"paths,omitempty"`
}

// GitCommit is one entry of the branch history.
type GitCommit struct {
	OID     string    `json:"oid"`
	Parents []string  `json:"parents,omitempty"`
	Author  string    `json:"author"`
	Email   string    `json:"email"`
	When    time.Time `json:"when"`
	Subject string    `json:"subject"`
}

// GitBranch is one local branch of the workspace repository.
type GitBranch struct {
	Name     string `json:"name"`
	OID      string `json:"oid"`
	Current  bool   `json:"current"`
	Upstream string `json:"upstream,omitempty"`
}

// BaselineOptions selects what a captured baseline inherits besides the tracked
// changes. Tracked changes are always inherited as a whole: staging part of a
// file's history would produce a tree that matches neither the source nor the
// base commit.
type BaselineOptions struct {
	// IncludeUntracked inherits untracked files. When false no untracked file is
	// captured, whatever Paths authorizes.
	IncludeUntracked bool `json:"include_untracked"`
	// Paths authorizes untracked files or directories. An empty list means every
	// untracked file that passes the secret, cache and junk rules. Authorization
	// overrides the cache and junk rules but never a secret: credentials are
	// never inherited into a candidate workspace.
	Paths []string `json:"paths,omitempty"`
}

// Baseline is the uncommitted state (B0) one workspace inherited from another.
// It is a read-only record: the same ID replays into any number of sibling
// workspaces, and replaying never touches the source workspace.
type Baseline struct {
	// ID identifies the captured record in the runner's state directory.
	ID string `json:"id"`
	// BaseCommit is the fixed commit every replayed workspace must sit on.
	BaseCommit string `json:"base_commit"`
	// SourceHead is the HEAD the changes were captured against.
	SourceHead string    `json:"source_head"`
	CreatedAt  time.Time `json:"created_at"`
	// Staged and Unstaged are the two inherited layers, Untracked the files that
	// were inherited and Excluded the ones the capture left out.
	Staged    []GitChange `json:"staged"`
	Unstaged  []GitChange `json:"unstaged"`
	Untracked []string    `json:"untracked"`
	Excluded  []string    `json:"excluded,omitempty"`
	// Digest covers the whole record, so a hand-edited baseline is refused.
	Digest string `json:"digest"`
}

// GitRoot validates an actual checkout without scanning its index or files.
// A zero ref is valid even for standalone runners without a state directory.
func (r *Runner) GitRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	if err := r.begin(ctx); err != nil {
		return "", err
	}
	defer r.workers.Done()
	r.worktreeOps.RLock()
	defer r.worktreeOps.RUnlock()
	defer startuptrace.Start("git_validate")()
	binding, err := r.bindGit(ctx, ref)
	if err != nil {
		return "", err
	}
	root, err := gitstate.Root(ctx, binding.view.cfg.Root)
	if err != nil {
		return "", err
	}
	if err := binding.verify(root); err != nil {
		return "", err
	}
	return root, nil
}

// GitStatus shares only concurrent reads of the same pinned checkout. Every
// caller verifies its own workspace and owns all slices in the returned value.
func (r *Runner) GitStatus(ctx context.Context, ref core.WorkspaceRef) (GitStatus, error) {
	return r.gitStatus(ctx, ref, gitstate.ReadStatus)
}

func (r *Runner) gitStatus(ctx context.Context, ref core.WorkspaceRef, read statusReader) (GitStatus, error) {
	if err := r.begin(ctx); err != nil {
		return GitStatus{}, err
	}
	defer r.workers.Done()
	r.worktreeOps.RLock()
	defer r.worktreeOps.RUnlock()
	binding, err := r.bindGit(ctx, ref)
	if err != nil {
		return GitStatus{}, err
	}
	status, err := r.readStatus(ctx, binding, read)
	if err != nil {
		return GitStatus{}, err
	}
	if err := binding.verify(status.Root); err != nil {
		return GitStatus{}, err
	}
	return GitStatus{
		Root:      status.Root,
		Head:      status.Head,
		Branch:    status.Branch,
		Detached:  status.Detached,
		Staged:    gitChanges(status.Staged),
		Unstaged:  gitChanges(status.Unstaged),
		Untracked: slices.Clone(status.Untracked),
		Conflicts: slices.Clone(status.Conflicts),
		Clean:     status.Clean,
	}, nil
}

// GitDiff renders a diff of the workspace. The reference workspace is only
// read, and the answer is bounded: an oversized diff fails instead of arriving
// cut in half.
func (r *Runner) GitDiff(ctx context.Context, ref core.WorkspaceRef, opts GitDiffOptions) (string, error) {
	root, err := r.gitRoot(ctx, ref)
	if err != nil {
		return "", err
	}
	return gitstate.Diff(ctx, root, gitstate.DiffOptions{
		Staged: opts.Staged,
		Base:   opts.Base,
		Paths:  opts.Paths,
	})
}

// GitLog reads the history of the workspace branch, newest first. A limit of
// zero means the default of 50; asking for more than 500 is refused rather than
// truncated. A branch without commits has an empty history, not an error.
func (r *Runner) GitLog(ctx context.Context, ref core.WorkspaceRef, limit int) ([]GitCommit, error) {
	root, err := r.gitRoot(ctx, ref)
	if err != nil {
		return nil, err
	}
	commits, err := gitstate.Log(ctx, root, limit)
	if err != nil {
		return nil, err
	}
	out := make([]GitCommit, 0, len(commits))
	for _, commit := range commits {
		out = append(out, GitCommit{
			OID:     commit.OID,
			Parents: commit.Parents,
			Author:  commit.Author,
			Email:   commit.Email,
			When:    commit.When,
			Subject: commit.Subject,
		})
	}
	return out, nil
}

// GitBranches lists the local branches of the workspace repository. An unborn
// branch has no ref yet, so it appears in GitStatus.Branch and not here.
func (r *Runner) GitBranches(ctx context.Context, ref core.WorkspaceRef) ([]GitBranch, error) {
	root, err := r.gitRoot(ctx, ref)
	if err != nil {
		return nil, err
	}
	branches, err := gitstate.Branches(ctx, root)
	if err != nil {
		return nil, err
	}
	out := make([]GitBranch, 0, len(branches))
	for _, branch := range branches {
		out = append(out, GitBranch{
			Name:     branch.Name,
			OID:      branch.OID,
			Current:  branch.Current,
			Upstream: branch.Upstream,
		})
	}
	return out, nil
}

// CaptureBaseline records the uncommitted state of a workspace as a baseline
// that sibling workspaces can inherit. The source is only read: no stash, no
// branch, no index write and no temporary commit. The capture is refused when
// the source changes while it is being read, when it has unresolved conflicts,
// when the requested base is not the commit the changes were made against, and
// when the runner has no state directory outside the repository.
func (r *Runner) CaptureBaseline(ctx context.Context, source core.WorkspaceRef, base string, opts BaselineOptions) (Baseline, error) {
	root, err := r.gitRoot(ctx, source)
	if err != nil {
		return Baseline{}, err
	}
	state, err := r.baselineStateDir()
	if err != nil {
		return Baseline{}, err
	}
	manifest, err := gitstate.Capture(ctx, root, base, gitstate.CaptureOptions{
		IncludeUntracked: opts.IncludeUntracked,
		Paths:            opts.Paths,
	}, state)
	if err != nil {
		return Baseline{}, err
	}
	return Baseline{
		ID:         manifest.ID,
		BaseCommit: manifest.BaseCommit,
		SourceHead: manifest.SourceHead,
		CreatedAt:  manifest.CreatedAt,
		Staged:     gitChanges(manifest.Staged),
		Unstaged:   gitChanges(manifest.Unstaged),
		Untracked:  manifest.Untracked,
		Excluded:   manifest.Excluded,
		Digest:     manifest.Digest,
	}, nil
}

// ReplayBaseline restores a captured baseline into a workspace the runner
// provisioned. The workspace must sit exactly on the baseline's base commit and
// must be clean: a baseline is never replayed over later work, so a user's own
// edits cannot be overwritten. The main working directory is refused outright,
// and the same baseline ID may be replayed into any number of sibling
// workspaces.
func (r *Runner) ReplayBaseline(ctx context.Context, target core.WorkspaceRef, id string) error {
	if target == (core.WorkspaceRef{}) {
		return core.ErrDenied
	}
	root, err := r.gitRoot(ctx, target)
	if err != nil {
		return err
	}
	state, err := r.baselineStateDir()
	if err != nil {
		return err
	}
	defer r.statusReads.writing()()
	return gitstate.Replay(ctx, root, id, state)
}

// gitRoot resolves the checkout a Git query addresses. A zero ref is the main
// working directory and does not require workspace support; any other ref must
// pass the managed-workspace verification first.
func (r *Runner) gitRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	if err := r.begin(ctx); err != nil {
		return "", err
	}
	defer r.workers.Done()
	if ref == (core.WorkspaceRef{}) {
		if _, err := r.directory("."); err != nil {
			return "", err
		}
		return r.cfg.Root, nil
	}
	return r.WorkspaceRoot(ctx, ref)
}

// baselineStateDir returns the directory baselines are persisted in. It must be
// configured and must live outside the repository: a state directory inside the
// checkout would show up in the very status queries this API answers. An empty
// or misplaced directory makes capture and replay fail rather than pick a
// location of their own.
func (r *Runner) baselineStateDir() (string, error) {
	state := r.cfg.StateDir
	if state == "" {
		return "", core.ErrUnsupported
	}
	if checkpointInside(state, r.cfg.Root) || checkpointInside(r.cfg.Root, state) {
		return "", core.ErrDenied
	}
	return state, nil
}

func gitChanges(list []gitstate.Change) []GitChange {
	out := make([]GitChange, 0, len(list))
	for _, change := range list {
		out = append(out, GitChange{Path: change.Path, Status: change.Status})
	}
	return out
}
