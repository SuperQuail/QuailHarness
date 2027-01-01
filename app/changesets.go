package app

import (
	"context"
	"errors"
	"slices"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// A task pins both its workspace generation and the path resolved at admission.
// A run or session filter never grants access to an arbitrary registered checkout.
func (e *Engine) checkpointScope(ctx context.Context, q *RollbackRequest, write bool) (*checkpointBinding, error) {
	r, err := e.bindCheckpoint(ctx)
	if err != nil {
		return nil, err
	}
	if write && r.identity != "" {
		if pending, err := e.RemotePending(ctx); err != nil {
			return nil, err
		} else if pending {
			return nil, core.ErrOutcomeUnknown
		}
	}
	if q.TaskID != "" {
		t, err := read[taskRow](ctx, e, "tasks", q.TaskID)
		if err != nil {
			return nil, err
		}
		if t.ID != q.TaskID || t.RunID == "" || t.SessionID == "" || q.RunID != "" && q.RunID != t.RunID || q.Workspace != (core.WorkspaceRef{}) && q.Workspace != t.Workspace {
			return nil, core.ErrDenied
		}
		q.RunID, q.Workspace = t.RunID, t.Workspace
	}
	if q.RunID != "" {
		run, err := read[runRow](ctx, e, "runs", q.RunID)
		if err != nil {
			return nil, err
		}
		if run.ID != q.RunID || run.SessionID == "" || q.SessionID != "" && q.SessionID != run.SessionID {
			return nil, core.ErrDenied
		}
		q.SessionID = run.SessionID
	}
	if q.SessionID == "" {
		return nil, core.ErrInvalid
	}
	if q.Workspace != (core.WorkspaceRef{}) {
		if r.identity != "" || e.worktrees == nil {
			return nil, core.ErrDenied
		}
		r.root, err = e.resolveWorkspace(ctx, q.Workspace)
		if err != nil {
			return nil, err
		}
	}
	err = e.store.View(ctx, func(tx Reader) error {
		s, err := get[sessionRow](tx, "sessions", q.SessionID)
		if err != nil {
			return err
		}
		if s.ID != q.SessionID {
			return core.ErrDenied
		}
		mode, err := scopedMode(tx, s.Scope, limitMode(e.cfg.Mode, s.AccessMode))
		if err != nil {
			return err
		}
		if write && mode == core.ReadOnly {
			return core.ErrDenied
		}
		if write {
			if err = rollbackIdle(tx, *q); err != nil {
				return err
			}
		}
		if q.TaskID != "" {
			_, _, err = e.checkpointOwner(tx, *q, q.TaskID, q.RunID, r.root, write)
			return err
		}
		if q.Workspace != (core.WorkspaceRef{}) {
			tasks, err := rows[taskRow](tx, "tasks")
			if err != nil {
				return err
			}
			for _, t := range tasks {
				if t.SessionID == q.SessionID && (q.RunID == "" || q.RunID == t.RunID) && t.Workspace == q.Workspace && t.WorkspacePath == r.root {
					return nil
				}
			}
			return core.ErrDenied
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

func rollbackIdle(tx Reader, q RollbackRequest) error {
	if q.Workspace.ID != "" {
		if err := checkWorkspaceAdmission(tx, q.Workspace); err != nil {
			return err
		}
	}
	s, err := get[sessionRow](tx, "sessions", q.SessionID)
	if err != nil {
		return err
	}
	if s.Busy != "" {
		return core.ErrBusy
	}
	tasks, err := rows[taskRow](tx, "tasks")
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Workspace == q.Workspace && t.Role != "" && !terminal(t.State) && t.Mode != core.ReadOnly {
			return core.ErrBusy
		}
	}
	jobs, err := rows[jobRow](tx, "jobs")
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if jobFinished(job.State) || job.NodeID != localNodeID {
			continue
		}
		call, err := get[callRow](tx, "tool_calls", job.CallID)
		if err != nil {
			return err
		}
		if call.Workspace == q.Workspace {
			return core.ErrBusy
		}
	}
	return nil
}

func (e *Engine) checkpointOwner(tx Reader, q RollbackRequest, task, run, root string, write bool) (taskRow, core.AccessMode, error) {
	t, err := get[taskRow](tx, "tasks", task)
	if err != nil {
		return t, "", err
	}
	if task == "" || run == "" || t.ID != task || t.RunID != run || t.SessionID != q.SessionID || t.Workspace != q.Workspace || t.root(root) != root || q.TaskID != "" && task != q.TaskID || q.RunID != "" && run != q.RunID {
		return t, "", core.ErrDenied
	}
	row, err := get[runRow](tx, "runs", run)
	if err != nil {
		return t, "", err
	}
	if row.ID != run || row.SessionID != q.SessionID {
		return t, "", core.ErrDenied
	}
	mode, err := e.attemptMode(tx, t)
	if err != nil {
		return t, "", err
	}
	if write && mode == core.ReadOnly {
		return t, "", core.ErrDenied
	}
	return t, mode, nil
}

func (e *Engine) selectedChanges(ctx context.Context, r *checkpointBinding, q RollbackRequest) ([]local.ChangeSet, error) {
	all, err := r.ChangeSets(ctx, q.Workspace)
	if err != nil {
		return nil, err
	}
	root := r.root
	var sets []local.ChangeSet
	err = e.store.View(ctx, func(tx Reader) error {
		seen := make(map[string]bool)
		for _, s := range all {
			if s.Workspace != q.Workspace || q.ChangeSetID != "" && s.ID != q.ChangeSetID || q.TaskID != "" && s.TaskID != q.TaskID || q.RunID != "" && s.RunID != q.RunID {
				continue
			}
			t, err := get[taskRow](tx, "tasks", s.TaskID)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if t.SessionID != q.SessionID {
				continue
			}
			if _, _, err = e.checkpointOwner(tx, q, s.TaskID, s.RunID, root, false); err != nil {
				return err
			}
			call, err := get[callRow](tx, "tool_calls", s.ActionID)
			if err != nil {
				return err
			}
			if s.ActionID == "" || call.Result.ActionID != s.ActionID || call.TaskID != s.TaskID || call.RunID != s.RunID || call.Workspace != q.Workspace || call.Root != t.root(e.cfg.Root) || call.Call.Tool.Name != s.Tool {
				return core.ErrDenied
			}
			if s.ParallelGroup != "" || len(s.ActionIDs) != 0 {
				if s.Tool != "exec_command" || !s.Uncertain || s.ParallelGroup == "" || len(s.ActionIDs) == 0 || s.ActionIDs[0] != s.ActionID {
					return core.ErrDenied
				}
				members := map[string]bool{}
				for _, id := range s.ActionIDs {
					member, err := get[callRow](tx, "tool_calls", id)
					if err != nil {
						return err
					}
					if id == "" || members[id] || member.ParallelGroup != s.ParallelGroup || member.Result.ActionID != id || member.Result.CallID != id ||
						member.TaskID != s.TaskID || member.RunID != s.RunID || member.Workspace != s.Workspace || member.Root != call.Root || member.Call.Tool.Name != s.Tool {
						return core.ErrDenied
					}
					members[id] = true
				}
			}
			if s.ID == "" || seen[s.ID] || s.Before == "" || s.After == "" {
				return core.ErrConflict
			}
			seen[s.ID] = true
			sets = append(sets, s)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if q.ChangeSetID != "" && len(sets) == 0 {
		return nil, core.ErrNotFound
	}
	return sets, nil
}

// Recheck each owner, including session and parent ceilings, outside the model call.
// Host policy callbacks may themselves use the store.
func (e *Engine) authorizeChanges(ctx context.Context, r *checkpointBinding, q RollbackRequest, sets []local.ChangeSet) error {
	root := r.root
	def, _ := core.BuiltinTool("write_file")
	for _, s := range sets {
		var t taskRow
		var mode core.AccessMode
		err := e.store.View(ctx, func(tx Reader) error {
			var err error
			t, mode, err = e.checkpointOwner(tx, q, s.TaskID, s.RunID, root, true)
			return err
		})
		if err != nil {
			return err
		}
		actual, err := r.CheckpointChanges(ctx, s.Before, s.After)
		if err != nil {
			return err
		}
		if !slices.Equal(actual, s.Changes) {
			return core.ErrConflict
		}
		for _, c := range actual {
			tc := core.ToolContext{Root: root, Mode: mode, Workspace: q.Workspace, TaskID: t.ID, RunID: t.RunID, Scope: t.Scope, Call: core.ToolCall{Tool: def.Ref, Args: raw(map[string]string{"path": c.Path, "operation": "rollback"})}}
			d, err := core.AuthorizeTool(ctx, tc, r, e.cfg.Policy)
			if err != nil {
				return err
			}
			if d.Verdict != "allow" {
				return core.ErrDenied
			}
		}
	}
	return ctx.Err()
}
