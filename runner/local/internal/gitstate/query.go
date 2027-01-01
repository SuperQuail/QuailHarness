package gitstate

import "context"

// Status is the answer to one read of a checkout: where HEAD is, the two change
// layers path by path, the untracked list and any unresolved conflict.
type Status struct {
	Root string `json:"root"`
	// Head is the full commit OID; empty when the branch has no commit yet.
	Head string `json:"head"`
	// Branch is the short branch name; empty when HEAD is detached.
	Branch   string `json:"branch"`
	Detached bool   `json:"detached"`
	// Staged holds HEAD-to-index changes, Unstaged index-to-working changes.
	Staged    []Change `json:"staged"`
	Unstaged  []Change `json:"unstaged"`
	Untracked []string `json:"untracked"`
	// Conflicts lists unmerged paths. A non-empty list blocks capture and replay.
	Conflicts []string `json:"conflicts"`
	// Clean reports whether nothing is staged, unstaged, untracked or conflicted.
	Clean bool `json:"clean"`
}

// Root checks the same checkout boundary as ReadStatus without reading HEAD,
// walking the working tree or comparing the index.
func Root(ctx context.Context, root string) (string, error) {
	repository, err := open(ctx, root)
	return repository.root, err
}

// ReadStatus reads the checkout at root. A plain directory is reported as
// invalid, a branch without commits as an empty Head, and a repository with
// changes in both layers as both layers separately.
func ReadStatus(ctx context.Context, root string) (Status, error) {
	repository, err := open(ctx, root)
	if err != nil {
		return Status{}, err
	}
	snapshot, err := repository.status(ctx)
	if err != nil {
		return Status{}, err
	}
	return Status{
		Root:      repository.root,
		Head:      snapshot.head.oid,
		Branch:    snapshot.head.branch,
		Detached:  snapshot.head.detached,
		Staged:    snapshot.staged,
		Unstaged:  snapshot.unstaged,
		Untracked: snapshot.untracked,
		Conflicts: snapshot.conflicts,
		Clean:     snapshot.clean(),
	}, nil
}

// Diff renders one comparison: the working files against the index by default,
// the index against HEAD when Staged is set, and against Base when it names a
// commit. The output is bounded; an oversized diff is an error.
func Diff(ctx context.Context, root string, opts DiffOptions) (string, error) {
	repository, err := open(ctx, root)
	if err != nil {
		return "", err
	}
	return repository.diff(ctx, opts)
}

// Log reads at most limit commits from HEAD, newest first.
func Log(ctx context.Context, root string, limit int) ([]Commit, error) {
	repository, err := open(ctx, root)
	if err != nil {
		return nil, err
	}
	return repository.log(ctx, limit)
}

// Branches lists the local branches with their tip and upstream.
func Branches(ctx context.Context, root string) ([]Branch, error) {
	repository, err := open(ctx, root)
	if err != nil {
		return nil, err
	}
	return repository.branches(ctx)
}
