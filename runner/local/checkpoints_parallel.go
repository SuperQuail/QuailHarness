package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/workspacelock"
)

func (r *Runner) confirmExecution(ctx context.Context, ex Execution) error {
	select {
	case <-r.lifetime.Done():
		return os.ErrClosed
	default:
	}
	if ctx.Err() != nil {
		return r.queueWaitError(ctx)
	}
	if ex.BeforeStart != nil {
		if err := ex.BeforeStart(); err != nil {
			return err
		}
	}
	return r.queueWaitError(ctx)
}

// Never wait on an OS lock inside a registry mutex. Poll only when another
// writer actually owns the lock, including a writer in a different process.
func waitForLock(ctx context.Context, stop <-chan struct{}, queued func(), name string, shared bool) (func(), error) {
	try := workspacelock.Try
	if shared {
		try = workspacelock.TryShared
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-stop:
			return nil, os.ErrClosed
		default:
		}
		release, err := try(name)
		if !errors.Is(err, core.ErrConflict) {
			return release, err
		}
		if queued != nil {
			queued()
			queued = nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-stop:
			return nil, os.ErrClosed
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func fileTargets(args json.RawMessage) ([]string, error) {
	var in struct {
		Path, From, To string
		Baselines      map[string]string
	}
	if json.Unmarshal(args, &in) != nil {
		return nil, core.ErrInvalid
	}
	var targets []string
	for _, p := range []string{in.Path, in.From, in.To} {
		if p != "" {
			targets = append(targets, p)
		}
	}
	for p := range in.Baselines {
		targets = append(targets, p)
	}
	if len(targets) == 0 {
		return nil, core.ErrInvalid
	}
	for i, p := range targets {
		if !filepath.IsLocal(p) || strings.ContainsAny(p, ":\x00") || slices.Contains(splitPath(p), "..") {
			return nil, core.ErrDenied
		}
		targets[i] = filepath.ToSlash(filepath.Clean(p))
		if targets[i] == "." {
			return nil, core.ErrDenied
		}
	}
	slices.Sort(targets)
	return slices.Compact(targets), nil
}

// Commands own write-<id> exclusively. File tools share it and reserve
// only their target files. Services own a separate shared guard that excludes
// restore, management and manual captures but does not serialize tools.
func (r *Runner) lockScheduled(ctx context.Context, root string, ex Execution, targets []string) (func(), string, error) {
	if !ex.queueDeadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, ex.queueDeadline)
		defer cancel()
	}
	id, err := workspacelock.Identity(root)
	if err != nil {
		return nil, "", err
	}
	dir := filepath.Dir(r.storeDir)
	var held []func()
	release := func() {
		for _, unlock := range slices.Backward(held) {
			unlock()
		}
	}
	acquire := func(key string, shared bool) error {
		free, err := waitForLock(ctx, r.lifetime.Done(), ex.OnQueued, filepath.Join(dir, key), shared)
		if err != nil {
			release()
			if ctx.Err() != nil {
				return r.queueWaitError(ctx)
			}
			return err
		}
		held = append(held, free)
		return nil
	}
	if ex.Service {
		err = acquire("services-"+id, true)
	} else {
		err = acquire("write-"+id, len(targets) != 0)
	}
	if err != nil {
		return nil, "", err
	}
	if len(targets) != 0 {
		// Include ancestor paths in shared mode so a move to an ancestor
		// cannot interleave. Sort before taking any lock to avoid AB/BA.
		locks := map[string]bool{}
		for _, p := range targets {
			if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
				p = strings.ToLower(p)
			}
			for parent := path.Dir(p); parent != "."; parent = path.Dir(parent) {
				if _, ok := locks[parent]; !ok {
					locks[parent] = true
				}
			}
			locks[p] = false
		}
		keys := make([]string, 0, len(locks))
		for key := range locks {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, p := range keys {
			if err := acquire("path-"+stateKey(id, p), locks[p]); err != nil {
				return nil, "", err
			}
		}
	}
	return release, id, nil
}

// A batch is scoped by the authorized owner and the exact checkout.
// Matching a caller-supplied group ID alone never confers membership.
type commandGroupKey struct {
	root, scope, run, task, lease, group string
	epoch                                int64
	ref                                  core.WorkspaceRef
	mode                                 core.AccessMode
	escalated                            bool
	policy                               CheckpointPolicy
}

type mutationBatches struct {
	sync.Mutex
	groups map[commandGroupKey]*commandGroup
}

type commandGroup struct {
	key     commandGroupKey
	ready   chan struct{}
	leader  *trackedAction
	failure error
	refs    int
}

func (r *Runner) joinCommandGroup(ctx context.Context, tc core.ToolContext, ex Execution) (*trackedAction, error) {
	key := commandGroupKey{root: r.cfg.Root, ref: tc.Workspace, scope: tc.Scope, run: tc.RunID,
		task: tc.TaskID, lease: tc.LeaseID, epoch: tc.LeaseEpoch, group: ex.GroupID,
		mode: tc.Mode, escalated: tc.WorkspaceEscalated, policy: r.cfg.Checkpoints}
	b := &r.writes
	for {
		b.Lock()
		g := b.groups[key]
		owner := g == nil
		if owner {
			if b.groups == nil {
				b.groups = make(map[commandGroupKey]*commandGroup)
			}
			g = &commandGroup{key: key, ready: make(chan struct{})}
			b.groups[key] = g
		}
		g.refs++
		b.Unlock()
		a := &trackedAction{group: g, runner: r, set: ChangeSet{ActionID: tc.ActionID}}
		if owner {
			head, err := r.beginTracking(ctx, tc, true, ex, nil)
			b.Lock()
			if err != nil {
				g.failure = err
				delete(b.groups, key)
			} else {
				head.set.ParallelGroup = ex.GroupID
				g.leader = head
			}
			close(g.ready)
			b.Unlock()
			if err != nil {
				return nil, err
			}
		} else {
			select {
			case <-g.ready:
			default:
				if ex.OnQueued != nil {
					ex.OnQueued()
				}
				select {
				case <-ctx.Done():
					a.abort()
					return nil, r.queueWaitError(ctx)
				case <-r.lifetime.Done():
					a.abort()
					return nil, os.ErrClosed
				case <-g.ready:
				}
			}
			if g.leader == nil {
				// Do not repeat a failed shared scan once per waiting command.
				if errors.Is(g.failure, core.ErrCheckpointTimeout) || errors.Is(g.failure, ErrCheckpointFailed) {
					return nil, g.failure
				}
				// The owner failed before its snapshot was ready. It may have
				// been cancelled independently; get our own admission.
				continue
			}
		}
		a.checkpointView = g.leader.checkpointView
		if err := a.admit(tc.ActionID); err != nil {
			a.abort()
			return nil, err
		}
		return a, nil
	}
}

func (a *trackedAction) started() {
	if g := a.group; g != nil {
		b := &a.runner.writes
		b.Lock()
		set := &g.leader.set
		set.ActionIDs = append(set.ActionIDs, a.set.ActionID)
		set.ActionID = set.ActionIDs[0]
		b.Unlock()
	}
}

func (a *trackedAction) abort() {
	if a.group != nil {
		_ = a.leaveGroup()
	} else {
		a.release()
	}
}

func (a *trackedAction) leaveGroup() error {
	b, g := &a.runner.writes, a.group
	b.Lock()
	g.refs--
	if g.refs != 0 {
		b.Unlock()
		return nil
	}
	delete(b.groups, g.key)
	b.Unlock()
	if g.leader == nil {
		return nil
	}
	if len(g.leader.set.ActionIDs) == 0 {
		g.leader.release()
		return nil
	}
	return g.leader.finish(nil)
}
