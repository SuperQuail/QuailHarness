package app

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Every step records the actual virtual transition, including approved merges.
// Inverting this transition on redo avoids reintroducing unrelated edits.
type rollbackStep struct{ ID, Before, After string }
type rollbackRecord struct {
	Request RollbackRequest
	Result  RollbackResult
	Redo    bool
	Steps   []rollbackStep
	Policy  local.CheckpointPolicy
}
type rollbackLog struct {
	Records []rollbackRecord
	Pending *rollbackRecord
}

const rollbackBucket = "workspace_rollbacks"

var rollbackWriters sync.Map

func loadRollbacks(tx Reader, key string) (rollbackLog, error) {
	log, err := get[rollbackLog](tx, rollbackBucket, key)
	if errors.Is(err, core.ErrNotFound) {
		return rollbackLog{}, nil
	}
	return log, err
}

// Finish an interrupted commit only if the workspace proves its outcome.
func settleRollback(log *rollbackLog, current string) error {
	if p := log.Pending; p != nil {
		switch current {
		case p.Result.After:
			log.Records = append(log.Records, *p)
		case p.Result.Before:
		default:
			return core.ErrOutcomeUnknown
		}
		log.Pending = nil
	}
	return nil
}

func (log rollbackLog) selectSteps(q RollbackRequest, sets []local.ChangeSet, redo bool) ([]rollbackStep, RollbackResult, error) {
	latest := map[string]rollbackStep{}
	undone := map[string]bool{}
	var prior RollbackResult
	var target []string
	for _, rec := range log.Records {
		if rec.Request.SessionID != q.SessionID || rec.Request.Workspace != q.Workspace {
			continue
		}
		if q.RollbackID != "" && rec.Result.ID == q.RollbackID && !rec.Redo {
			target = rec.Result.ChangeSetIDs
		}
		for _, step := range rec.Steps {
			latest[step.ID] = step
			undone[step.ID] = !rec.Redo
		}
	}
	if q.RollbackID != "" && (!redo || len(target) == 0) {
		return nil, prior, core.ErrNotFound
	}
	var steps []rollbackStep
	var ids []string
	for _, s := range sets {
		if target != nil && !slices.Contains(target, s.ID) {
			continue
		}
		ids = append(ids, s.ID)
		if undone[s.ID] != redo {
			continue
		}
		last, ok := latest[s.ID]
		if !ok {
			last = rollbackStep{s.ID, s.Before, s.After}
		}
		steps = append(steps, rollbackStep{s.ID, last.After, last.Before})
	}
	if len(ids) == 0 || target != nil && len(ids) != len(target) {
		return nil, prior, core.ErrNotFound
	}
	if q.RollbackID != "" {
		for i := len(log.Records) - 1; i >= 0; i-- {
			rec := log.Records[i]
			if rec.Result.ID == q.RollbackID {
				break
			}
			if rec.Redo && rec.Request.RollbackID == q.RollbackID {
				return nil, rec.Result, nil
			}
			for _, id := range rec.Result.ChangeSetIDs {
				if slices.Contains(target, id) {
					return nil, prior, core.ErrConflict
				}
			}
		}
	}
	if len(steps) == 0 {
		for i := len(log.Records) - 1; i >= 0; i-- {
			rec := log.Records[i]
			if rec.Request.SessionID != q.SessionID || rec.Request.Workspace != q.Workspace {
				continue
			}
			// A broader request may have applied only the remaining subset.
			// Never return a stale receipt after another overlapping transition.
			for _, id := range rec.Result.ChangeSetIDs {
				if !slices.Contains(ids, id) {
					continue
				}
				if rec.Redo == redo && (rec.Request == q || slices.Equal(rec.Result.ChangeSetIDs, ids)) {
					return nil, rec.Result, nil
				}
				return nil, prior, core.ErrConflict
			}
		}
		return nil, prior, core.ErrNotFound
	}
	if !redo {
		slices.Reverse(steps)
	}
	return steps, prior, nil
}

type rollbackObserver interface {
	CaptureForRollback(context.Context, core.WorkspaceRef) (local.Snapshot, local.CheckpointPolicy, error)
	RollbackVersion(context.Context, core.WorkspaceRef, local.CheckpointPolicy) (string, error)
}

func (b *checkpointBinding) captureForRollback(ctx context.Context, ref core.WorkspaceRef) (local.Snapshot, local.CheckpointPolicy, error) {
	if r, ok := b.checkpointRunner.(rollbackObserver); ok {
		return r.CaptureForRollback(ctx, ref)
	}
	snap, err := b.CaptureCheckpoint(ctx, ref)
	return snap, local.CheckpointPolicy{}, err
}

func (b *checkpointBinding) pendingVersion(ctx context.Context, ref core.WorkspaceRef, policy local.CheckpointPolicy) (string, error) {
	if r, ok := b.checkpointRunner.(rollbackObserver); ok {
		return r.RollbackVersion(ctx, ref, policy)
	}
	if policy != (local.CheckpointPolicy{}) {
		return "", core.ErrOutcomeUnknown
	}
	snap, err := b.CaptureCheckpoint(ctx, ref)
	return snap.ID, err
}

func (e *Engine) applyRollback(ctx context.Context, q RollbackRequest, decide ConflictDecision, model core.LanguageModel, redo bool) (RollbackResult, error) {
	var zero RollbackResult
	r, err := e.checkpointScope(ctx, &q, true)
	if err != nil {
		return zero, err
	}
	root := r.root
	key := r.key(q.Workspace)
	if _, busy := rollbackWriters.LoadOrStore(key, true); busy {
		return zero, core.ErrBusy
	}
	defer rollbackWriters.Delete(key)
	// DataDir engines share this stable lock file. Never unlink a locked inode.
	st, native := e.store.(*recordStore)
	durableLock := native && st.db != nil && st.db.Root != nil
	if durableLock {
		f, err := st.db.Root.OpenFile("rollback-"+key+".lock", os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return zero, err
		}
		defer f.Close()
		if err = lockRollbackFile(f); err != nil {
			return zero, err
		}
	}
	sets, err := e.selectedChanges(ctx, r, q)
	if err != nil {
		return zero, err
	}
	if len(sets) == 0 {
		return zero, core.ErrNotFound
	}
	var log rollbackLog
	if err = e.store.View(ctx, func(tx Reader) error { var err error; log, err = loadRollbacks(tx, key); return err }); err != nil {
		return zero, err
	}
	if log.Pending != nil {
		if r.identity != "" {
			return zero, core.ErrOutcomeUnknown
		}
		if !durableLock && (!native || st.db != nil) {
			return zero, core.ErrBusy
		}
		pendingID := log.Pending.Result.ID
		version, err := r.pendingVersion(ctx, q.Workspace, log.Pending.Policy)
		if err != nil {
			return zero, err
		}
		if err = settleRollback(&log, version); err != nil {
			return zero, err
		}
		err = e.store.Update(ctx, func(tx Transaction) error {
			current, err := loadRollbacks(tx, key)
			if err != nil {
				return err
			}
			if current.Pending == nil || current.Pending.Result.ID != pendingID {
				return core.ErrConflict
			}
			return put(tx, rollbackBucket, key, log)
		})
		if err != nil {
			return zero, err
		}
	}
	steps, prior, err := log.selectSteps(q, sets, redo)
	if err != nil {
		return zero, err
	}
	if len(steps) == 0 {
		return prior, nil
	}
	snapshot, policy, err := r.captureForRollback(ctx, q.Workspace)
	if err != nil {
		return zero, err
	}
	selected := map[string]bool{}
	for _, step := range steps {
		selected[step.ID] = true
	}
	sets = slices.DeleteFunc(sets, func(s local.ChangeSet) bool { return !selected[s.ID] })
	if q.ChangeSetID == "" {
		var uncertain []string
		for _, s := range sets {
			if s.Uncertain {
				uncertain = append(uncertain, s.ID)
			}
		}
		if len(uncertain) > 0 {
			return zero, &UncertainChangeSetError{ChangeSetIDs: uncertain}
		}
	}
	if err = e.authorizeChanges(ctx, r, q, sets); err != nil {
		return zero, err
	}
	res := RollbackResult{Before: snapshot.ID}
	for _, s := range sets {
		res.ChangeSetIDs = append(res.ChangeSetIDs, s.ID)
	}
	check := func() error {
		binding, err := e.checkpointScope(ctx, &q, true)
		if err != nil {
			return err
		}
		if binding.key(q.Workspace) != key {
			return core.ErrConflict
		}
		if err := e.authorizeChanges(ctx, r, q, sets); err != nil {
			return err
		}
		live, currentPolicy, err := r.captureForRollback(ctx, q.Workspace)
		if err != nil {
			return err
		}
		if live.ID != snapshot.ID || currentPolicy != policy {
			return core.ErrConflict
		}
		return ctx.Err()
	}
	virtual, conflicts, err := previewRollback(ctx, r, snapshot.ID, steps, nil, nil)
	if err != nil {
		return zero, err
	}
	if len(conflicts) > 0 {
		res.Conflicts = conflicts
		approved := false
		if decide != nil {
			approved, err = decide(ctx, slices.Clone(conflicts))
			if err != nil {
				return zero, err
			}
		}
		if !approved {
			res.State = "Cancelled"
			return res, nil
		}
		if model == nil {
			return zero, core.ErrInvalid
		}
		if err = check(); err != nil {
			return zero, err
		}
		virtual, _, err = previewRollback(ctx, r, snapshot.ID, steps, conflicts, model)
		if err != nil {
			return zero, err
		}
	}
	res.After = virtual[len(virtual)-1].After
	plan, err := r.PlanBetween(ctx, res.Before, res.After, res.Before)
	if err != nil {
		return zero, err
	}
	allowed := map[string]bool{}
	for _, s := range sets {
		for _, c := range s.Changes {
			allowed[c.Path] = true
		}
	}
	for _, c := range plan.Changes {
		if !allowed[c.Path] {
			return zero, core.ErrDenied
		}
	}
	if len(plan.Conflicts) > 0 {
		return zero, core.ErrConflict
	}
	if err = check(); err != nil {
		return zero, err
	}
	res.ID, res.State = uid(), "Applied"
	rec := rollbackRecord{Request: q, Result: res, Redo: redo, Steps: virtual, Policy: policy}
	kind := "rollback"
	if redo {
		kind = "redo"
	}
	intent, err := e.changeIntent(r, kind, res.ID, key, q, plan)
	if err != nil {
		return zero, err
	}
	// Journal before calling the runner. Store transactions never span filesystem or model calls.
	err = e.store.Update(ctx, func(tx Transaction) error {
		current, err := loadRollbacks(tx, key)
		if err != nil {
			return err
		}
		if current.Pending != nil {
			return core.ErrBusy
		}
		if err = rollbackIdle(tx, q); err != nil {
			return err
		}
		for _, s := range sets {
			if _, _, err = e.checkpointOwner(tx, q, s.TaskID, s.RunID, root, true); err != nil {
				return err
			}
		}
		if len(current.Records) != len(log.Records) {
			return core.ErrConflict
		}
		if intent.ID != "" {
			if err = e.admitRemote(tx, intent); err != nil {
				return err
			}
		}
		current.Pending = &rec
		return put(tx, rollbackBucket, key, current)
	})
	if err != nil {
		return zero, err
	}
	if intent.ID != "" {
		if err = e.applyRemoteChange(ctx, r, intent, plan); err != nil {
			return zero, err
		}
		return res, nil
	}
	actual, applyErr := r.ApplyChange(ctx, q.Workspace, plan, nil)
	if applyErr == nil && actual.ID != res.After {
		return zero, core.ErrOutcomeUnknown
	}
	err = e.store.Update(context.WithoutCancel(ctx), func(tx Transaction) error {
		current, err := loadRollbacks(tx, key)
		if err != nil {
			return err
		}
		if current.Pending == nil || current.Pending.Result.ID != res.ID {
			return core.ErrConflict
		}
		current.Pending = nil
		if applyErr == nil {
			current.Records = append(current.Records, rec)
		}
		return put(tx, rollbackBucket, key, current)
	})
	if applyErr != nil {
		return zero, errors.Join(applyErr, err)
	}
	if err != nil {
		return res, errors.Join(core.ErrOutcomeUnknown, err)
	}
	return res, nil
}

// The first pass holds conflicting paths at their current contents to discover
// independent conflicts across the batch. These objects never reach the workspace.
func previewRollback(ctx context.Context, r checkpointPlanner, current string, steps []rollbackStep, approved []RollbackConflict, model core.LanguageModel) ([]rollbackStep, []RollbackConflict, error) {
	var out []rollbackStep
	var conflicts []RollbackConflict
	seen := map[string]bool{}
	for _, c := range approved {
		seen[c.Path] = true
	}
	for _, step := range steps {
		p, err := r.PlanBetween(ctx, step.Before, step.After, current)
		if err != nil {
			return nil, nil, err
		}
		var resolutions map[string][]byte
		if len(p.Conflicts) > 0 {
			if approved != nil {
				for _, c := range p.Conflicts {
					if !seen[c.Path] {
						return nil, nil, core.ErrConflict
					}
				}
				resolutions, err = resolveRollback(ctx, r, p, model)
				if err != nil {
					return nil, nil, err
				}
			} else {
				resolutions = map[string][]byte{}
				for _, c := range p.Conflicts {
					if !seen[c.Path] {
						conflicts = append(conflicts, RollbackConflict{c.Path, c.Reason})
						seen[c.Path] = true
					}
					b, err := r.ReadCheckpoint(ctx, current, c.Path)
					if errors.Is(err, os.ErrNotExist) {
						b = nil
					} else if err != nil {
						return nil, nil, err
					} else if len(b) == 0 {
						b = []byte{}
					}
					resolutions[c.Path] = b
				}
			}
		}
		next, err := r.PreviewChange(ctx, p, resolutions)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, rollbackStep{step.ID, current, next.ID})
		current = next.ID
	}
	return out, conflicts, nil
}
