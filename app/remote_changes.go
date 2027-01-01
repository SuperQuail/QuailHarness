package app

import (
	"context"
	"errors"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type identifiedChangeRunner interface {
	ApplyChangeWithID(context.Context, string, core.WorkspaceRef, local.ChangePlan, map[string][]byte) (local.Snapshot, error)
}

func (e *Engine) changeIntent(r *checkpointBinding, kind, id, key string, q RollbackRequest, plan local.ChangePlan) (remoteAction, error) {
	if r.identity == "" {
		return remoteAction{}, nil
	}
	if _, err := e.remoteRunner(); err != nil {
		return remoteAction{}, err
	}
	if _, ok := r.checkpointRunner.(identifiedChangeRunner); !ok {
		return remoteAction{}, core.ErrUnsupported
	}
	if r.identity != e.remote.Identity || r.root != e.remote.Root || plan.After == "" {
		return remoteAction{}, core.ErrConflict
	}
	return remoteAction{RemoteOperation: RemoteOperation{ID: id, Kind: kind, State: "Dispatched"}, Target: e.remote, Scope: q.SessionID, RollbackKey: key, After: plan.After, Digest: digest(raw([]any{kind, q, plan}))}, nil
}

func (e *Engine) applyRemoteChange(ctx context.Context, r *checkpointBinding, a remoteAction, plan local.ChangePlan) error {
	actual, err := r.checkpointRunner.(identifiedChangeRunner).ApplyChangeWithID(ctx, a.ID, core.WorkspaceRef{}, plan, nil)
	result := a.result(raw(actual), err)
	if er := e.finishChange(ctx, a, result, "executor"); er != nil {
		return errors.Join(core.ErrOutcomeUnknown, er)
	}
	return err
}

// A remote Pending record is resolved only by its own receipt. The current
// contents alone cannot prove whether the original request is still in flight.
func (e *Engine) finishChange(ctx context.Context, a remoteAction, result core.ToolResult, source string) error {
	state := result.State
	if state == "Succeeded" {
		var snap local.Snapshot
		if decode(result.Data, &snap) != nil || snap.ID != a.After {
			state = "Unknown"
		}
	}
	err := e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		cur, err := get[remoteAction](tx, remoteActions, a.ID)
		if err != nil {
			return err
		}
		if cur.Target != a.Target || cur.Digest != a.Digest || cur.After != a.After || cur.RollbackKey != a.RollbackKey {
			return core.ErrConflict
		}
		if !cur.open() {
			if cur.State == state {
				return nil
			}
			return core.ErrConflict
		}
		if state != "Unknown" && cur.RollbackKey != "" {
			log, err := loadRollbacks(tx, cur.RollbackKey)
			if err != nil {
				return err
			}
			if log.Pending == nil || log.Pending.Result.ID != cur.ID || log.Pending.Result.After != cur.After {
				return core.ErrConflict
			}
			if state == "Succeeded" {
				log.Records = append(log.Records, *log.Pending)
			}
			log.Pending = nil
			if err = put(tx, rollbackBucket, cur.RollbackKey, log); err != nil {
				return err
			}
		}
		if state == "Unknown" && cur.State == state {
			return nil
		}
		cur.observe(source, state)
		return saveRemote(tx, cur)
	})
	if err == nil && state == "Unknown" {
		return core.ErrOutcomeUnknown
	}
	return err
}
