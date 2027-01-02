package local

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/superquail/quailharness/core"
)

type trackedAction struct {
	*checkpointView
	runner    *Runner
	set       ChangeSet
	args      json.RawMessage
	skipped   map[string]bool
	skipCount atomic.Int64
	group     *commandGroup
	service   bool
	targets   []string
}

func (a *trackedAction) skippedFiles() int {
	if a == nil {
		return 0
	}
	if a.group != nil {
		return a.group.leader.skippedFiles()
	}
	return int(a.skipCount.Load())
}

func (a *trackedAction) disabled() bool { return a != nil && a.policy.Disabled }

func (a *trackedAction) snapshot(ctx context.Context) (Snapshot, error) {
	if a.disabled() {
		return Snapshot{}, nil
	}
	s, err := a.capture(ctx, true, a.runner.checkpointCache, a.skipped, a.targets...)
	a.skipCount.Store(int64(len(a.skipped)))
	return s, err
}

// The workspace lock is held, but the action has not yet been admitted.
// Keep this deadline separate from both queue time and process execution.
func (a *trackedAction) beforeCommand(ctx context.Context, id string) (Snapshot, error) {
	if id != "" {
		// A previous process may have admitted this action. Its unknown
		// outcome takes precedence even if the new scan would time out.
		if _, err := os.Lstat(a.marker(id)); err == nil {
			return Snapshot{}, core.ErrOutcomeUnknown
		} else if !errors.Is(err, os.ErrNotExist) {
			return Snapshot{}, err
		}
	}
	scan, cancel := context.WithTimeout(ctx, a.runner.cfg.CommandCheckpointTimeout)
	defer cancel()
	// A long cold scan must not delay Close until its own deadline.
	detach := context.AfterFunc(a.runner.lifetime, cancel)
	defer detach()
	before, err := a.snapshot(scan)
	if a.runner.lifetime.Err() != nil {
		return Snapshot{}, os.ErrClosed
	}
	if errors.Is(err, context.DeadlineExceeded) || scan.Err() == context.DeadlineExceeded {
		return Snapshot{}, core.ErrCheckpointTimeout
	}
	return before, err
}

func (r *Runner) track(ctx context.Context, tc core.ToolContext) (action *trackedAction, err error) {
	defer func() { err = checkpointFailure(err) }()
	ex, scheduled := executionFrom(ctx)
	var targets []string
	if scheduled {
		if tc.Call.Tool.Name == "exec_command" {
			var in command
			if json.Unmarshal(tc.Call.Args, &in) != nil {
				return nil, core.ErrInvalid
			}
			ex.Service = ex.Service && (in.Background || in.TTY)
			if !ex.Service && ex.GroupID != "" && tc.RunID != "" && tc.TaskID != "" && tc.ActionID != "" {
				return r.joinCommandGroup(ctx, tc, ex)
			}
		} else {
			targets, err = fileTargets(tc.Call.Args)
			if err != nil {
				return nil, err
			}
			ex.Service = false
		}
	}
	a, err := r.beginTracking(ctx, tc, scheduled, ex, targets)
	if err != nil {
		return nil, err
	}
	if err := a.admit(tc.ActionID); err != nil {
		a.release()
		return nil, err
	}
	return a, nil
}

func (r *Runner) beginTracking(ctx context.Context, tc core.ToolContext, scheduled bool, ex Execution, targets []string) (*trackedAction, error) {
	lock := r.lockDirectory
	if scheduled {
		lock = func(root string) (func(), string, error) {
			return r.lockScheduled(ctx, root, ex, targets)
		}
	}
	v, err := r.openCheckpointView(ctx, tc.Workspace, true, lock)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			v.release()
		}
	}()
	if v.root != r.cfg.Root {
		return nil, core.ErrDenied
	}
	if err = privateDir(v.history); err != nil {
		return nil, err
	}
	a := &trackedAction{checkpointView: v, runner: r, skipped: make(map[string]bool), service: ex.Service, targets: targets}
	if !a.service && !a.disabled() {
		var before Snapshot
		if tc.Call.Tool.Name == "exec_command" {
			before, err = a.beforeCommand(ctx, tc.ActionID)
		} else {
			before, err = a.snapshot(ctx)
		}
		if err != nil {
			return nil, err
		}
		a.set.Before = before.ID
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	ok = true
	a.set = ChangeSet{
		ID: rand.Text(), TaskID: tc.TaskID, RunID: tc.RunID, ActionID: tc.ActionID,
		Workspace: tc.Workspace, Before: a.set.Before, Tool: tc.Call.Tool.Name,
	}
	if a.set.Tool != "exec_command" {
		a.args = tc.Call.Args
	}
	return a, nil
}

func (a *trackedAction) marker(id string) string {
	return filepath.Join(a.history, "action-"+stateKey(id))
}

// Reserve every action separately even when several commands share a snapshot.
func (a *trackedAction) admit(id string) error {
	if id == "" {
		return nil
	}
	f, err := os.OpenFile(a.marker(id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return core.ErrOutcomeUnknown
	}
	if err != nil {
		return err
	}
	return f.Close()
}

func (a *trackedAction) finish(data json.RawMessage) (err error) {
	if a.group != nil {
		return a.leaveGroup()
	}
	defer a.release()
	defer func() {
		a.skipped = nil
		err = checkpointFailure(err)
	}()
	if a.disabled() || a.service {
		return nil
	}
	// The caller may already have timed out after the mutation committed.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := a.runner.directory("."); err != nil {
		return err
	}
	if _, err := a.runner.store(); err != nil {
		return err
	}
	after, err := a.snapshot(ctx)
	if err != nil {
		return err
	}
	set := a.set
	if set.Before == after.ID {
		return nil
	}
	set.After = after.ID
	changes, err := a.Changes(ctx, set.Before, set.After)
	if err != nil {
		return err
	}
	if len(changes) == 0 {
		return nil
	}
	set.Changes = changes
	if set.Tool == "exec_command" {
		set.Uncertain = true
	} else {
		if len(data) == 0 {
			// Cancellation can lose the receipt after a commit. Limit the
			// observation to declared targets and require explicit review.
			set.Uncertain = true
			set.Changes = declaredChanges(a.args, changes)
		} else {
			set.Changes = verifiedChanges(data, changes)
		}
		slices.SortFunc(set.Changes, func(x, y Change) int { return strings.Compare(x.Path, y.Path) })
		if len(set.Changes) == 0 {
			return nil
		}
		if len(set.Changes) != len(changes) {
			// The app composes entire snapshot pairs. Filtering just the display list
			// would still let undo remove an unrelated external edit.
			target, err := a.Project(ctx, set.Before, set.After, set.Changes)
			if err != nil {
				return err
			}
			set.After = target.ID
		}
	}
	if len(a.targets) > 0 {
		release, err := waitForLock(ctx, nil, nil, filepath.Join(a.history, "publish.lock"), false)
		if err != nil {
			return err
		}
		defer release()
	}
	return saveChangeSet(a.history, set)
}

func declaredChanges(args []byte, changes []Change) []Change {
	var in struct {
		Path, From, To string
		Baselines      map[string]string
	}
	if json.Unmarshal(args, &in) != nil {
		return nil
	}
	targets := map[string]bool{}
	for _, p := range []string{in.Path, in.From, in.To} {
		targets[filepath.ToSlash(filepath.Clean(p))] = true
	}
	for p := range in.Baselines {
		targets[filepath.ToSlash(filepath.Clean(p))] = true
	}
	var out []Change
	for _, c := range changes {
		if targets[c.Path] {
			out = append(out, c)
		}
	}
	return out
}

func verifiedChanges(data []byte, changes []Change) []Change {
	var result struct {
		Path, From, To, Version string
		Previous                string `json:"previous_version"`
		Versions                map[string]string
		PreviousVersions        map[string]string `json:"previous_versions"`
		Deleted                 bool
	}
	if json.Unmarshal(data, &result) != nil {
		return nil
	}
	clean := func(p string) string { return filepath.ToSlash(filepath.Clean(p)) }
	if result.From != "" {
		var from, to Change
		for _, c := range changes {
			switch c.Path {
			case clean(result.From):
				from = c
			case clean(result.To):
				to = c
			}
		}
		if from.Kind != "delete" || to.After == "" || from.Before != to.After || from.BeforeMode != to.AfterMode {
			return nil
		}
		return []Change{from, to}
	}
	if result.Path != "" {
		result.Versions = map[string]string{result.Path: result.Version}
		result.PreviousVersions = map[string]string{result.Path: result.Previous}
	}
	version := func(id string) string {
		if id == "" {
			return "absent"
		}
		return "sha256:" + id
	}
	byPath := map[string]Change{}
	for _, c := range changes {
		byPath[c.Path] = c
	}
	var out []Change
	for path, v := range result.Versions {
		c, ok := byPath[clean(path)]
		if !ok || result.PreviousVersions[path] != version(c.Before) {
			continue
		}
		if result.Deleted && c.After == "" || v == version(c.After) {
			out = append(out, c)
		}
	}
	return out
}

func saveChangeSet(dir string, set ChangeSet) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	seq := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			seq++
		}
	}
	f, err := os.CreateTemp(dir, "pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(set)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Link(f.Name(), filepath.Join(dir, fmt.Sprintf("%020d-%s.json", seq, set.ID)))
}

func (r *Runner) ChangeSets(ctx context.Context, ref core.WorkspaceRef) ([]ChangeSet, error) {
	return withCheckpoint(ctx, r, ref, false, func(v *checkpointView) ([]ChangeSet, error) {
		if err := privateDir(v.history); err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(v.history)
		if err != nil {
			return nil, err
		}
		var sets []ChangeSet
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			if !entry.Type().IsRegular() {
				return nil, core.ErrDenied
			}
			b, err := os.ReadFile(filepath.Join(v.history, entry.Name()))
			if err != nil {
				return nil, err
			}
			var set ChangeSet
			if json.Unmarshal(b, &set) != nil || set.Workspace != ref || set.ID == "" {
				return nil, core.ErrDenied
			}
			sets = append(sets, set)
		}
		return sets, nil
	})
}
