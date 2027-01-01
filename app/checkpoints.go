package app

import (
	"context"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// RollbackRequest filters by intersection. An empty Workspace selects the task's workspace or the main root.
type RollbackRequest struct {
	SessionID, RunID, TaskID, ChangeSetID string
	Workspace                             core.WorkspaceRef
	RollbackID                            string // optional for Redo
}

// UncertainChangeSetError blocks a batch until the host reviews the listed
// changes and explicitly selects a single ChangeSetID in the same scope.
type UncertainChangeSetError struct{ ChangeSetIDs []string }

func (e *UncertainChangeSetError) Error() string {
	return "uncertain authorship: review changes and select one ChangeSetID explicitly: " + strings.Join(e.ChangeSetIDs, ", ")
}
func (e *UncertainChangeSetError) Unwrap() error { return core.ErrConflict }

type RollbackConflict struct{ Path, Reason string }
type ConflictDecision func(context.Context, []RollbackConflict) (bool, error)
type RollbackResult struct {
	ID, State     string
	Before, After string
	ChangeSetIDs  []string
	Conflicts     []RollbackConflict
}

func (e *Engine) Rollback(ctx context.Context, req RollbackRequest, decide ConflictDecision, model core.LanguageModel) (RollbackResult, error) {
	return e.applyRollback(ctx, req, decide, model, false)
}

func (e *Engine) Redo(ctx context.Context, req RollbackRequest, decide ConflictDecision, model core.LanguageModel) (RollbackResult, error) {
	return e.applyRollback(ctx, req, decide, model, true)
}

func (e *Engine) CaptureCheckpoint(ctx context.Context, req RollbackRequest) (local.Snapshot, error) {
	r, err := e.checkpointScope(ctx, &req, false)
	if err != nil {
		return local.Snapshot{}, err
	}
	return r.CaptureCheckpoint(ctx, req.Workspace)
}

func (e *Engine) ChangeSets(ctx context.Context, req RollbackRequest) ([]local.ChangeSet, error) {
	r, err := e.checkpointScope(ctx, &req, false)
	if err != nil {
		return nil, err
	}
	return e.selectedChanges(ctx, r, req)
}
