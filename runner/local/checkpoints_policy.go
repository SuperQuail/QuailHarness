package local

import (
	"context"
	"errors"
	"fmt"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/checkpoint"
)

// CheckpointPolicy applies to runners with StateDir. Disabled turns off
// automatic recording only. Explicit snapshots always require every in-scope
// file to fit the store's hard limit.
type CheckpointPolicy struct {
	Disabled          bool
	IncludeGitIgnored bool
	// MaxFileBytes lowers the automatic limit. Zero selects 64 MiB.
	MaxFileBytes int64
}

// ErrCheckpointFailed identifies a failed checkpoint without requiring
// callers to expose a path from the underlying local error.
var ErrCheckpointFailed = errors.New("local checkpoint failed")

func checkpointFailure(err error) error {
	if err == nil || errors.Is(err, ErrCheckpointFailed) || errors.Is(err, core.ErrConflict) || errors.Is(err, core.ErrOutcomeUnknown) || errors.Is(err, core.ErrQueueTimeout) ||
		errors.Is(err, core.ErrCheckpointTimeout) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrCheckpointFailed, err)
}

// CaptureForRollback uses the same coverage as automatic change sets but
// re-reads file contents. A skipped file cannot be targeted by the plan.
func (r *Runner) CaptureForRollback(ctx context.Context, ref core.WorkspaceRef) (Snapshot, CheckpointPolicy, error) {
	var policy CheckpointPolicy
	snap, err := withCheckpoint(ctx, r, ref, false, func(v *checkpointView) (Snapshot, error) {
		policy = CheckpointPolicy{IncludeGitIgnored: v.policy.IncludeGitIgnored, MaxFileBytes: v.autoLimit()}
		return v.capture(ctx, true, nil, nil)
	})
	return snap, policy, err
}

// RollbackVersion checks an interrupted rollback using its recorded scope.
// Never import file contents under an old, potentially wider policy.
func (r *Runner) RollbackVersion(ctx context.Context, ref core.WorkspaceRef, policy CheckpointPolicy) (string, error) {
	return withCheckpoint(ctx, r, ref, false, func(v *checkpointView) (string, error) {
		v.policy = policy
		opts, err := v.options(ctx)
		if err != nil {
			return "", checkpointFailure(err)
		}
		opts.AutoLimit = v.autoLimit()
		id, err := v.VerifyID(ctx, v.root, opts)
		return id, checkpointFailure(err)
	})
}

func (v *checkpointView) capture(ctx context.Context, partial bool, cache *checkpoint.Cache, skipped map[string]bool, targets ...string) (snap Snapshot, err error) {
	defer func() { err = checkpointFailure(err) }()
	opts, err := v.options(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if partial {
		opts.AutoLimit = v.autoLimit()
		opts.Cache = cache
		opts.Skipped = skipped
		opts.Targets = targets
		if len(targets) != 0 {
			opts.Cache = nil
		}
	}
	return v.Capture(ctx, v.root, opts)
}

func (v *checkpointView) autoLimit() int64 {
	if v.policy.MaxFileBytes == 0 {
		return checkpoint.MaxFileBytes
	}
	return v.policy.MaxFileBytes
}
