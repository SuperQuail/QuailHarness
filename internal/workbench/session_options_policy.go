package workbench

import (
	"context"
	"errors"
	"fmt"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func (h *host) checkDefaultPermission(q request) error {
	store := h.store()
	if store == nil {
		return errSettings
	}
	current := store.Snapshot()
	if current.Version != q.Version {
		return settings.ErrConflict
	}
	return h.policy().CheckDefault(accessMode(current.Document.Preferences.Permission), policySettings(q.Document), q.Decision == "confirm")
}

// List already projects the effective mode and last measured context in the
// same read snapshot as the session version. Do not reopen its transcript.
func (m modelCatalog) sessionFields(s app.SessionInfo) object {
	fields := object{"modelID": m.frontendID(s.ModelID)}
	if s.ReasoningEffort != "" {
		fields["reasoningEffort"] = s.ReasoningEffort
	}
	if name := permissionName(s.AccessMode); name != "" {
		fields["permission"] = name
	}
	if catalog.KnownReference(s.ReferenceMode) {
		fields["mode"] = s.ReferenceMode
	}
	if s.ContextTokens > 0 {
		fields["tokens"] = s.ContextTokens
	}
	return fields
}

var (
	errApprovalModel        = catalog.ErrApprovalModel
	errSessionModelConflict = fmt.Errorf("%w: session or active run changed", core.ErrConflict)
	errSessionModelBusy     = fmt.Errorf("%w: cannot switch models at this step", core.ErrBusy)
	errSessionModelPolicy   = app.ErrRunOptions
)

func (h *host) sessionOptions(ctx context.Context, e *app.Engine, q request) (object, error) {
	if h.manager == nil || e == nil {
		return nil, core.ErrDenied
	}
	if q.WorkspaceID == "" {
		return nil, core.ErrInvalid
	}
	if h.store() == nil {
		return nil, errSettings
	}
	if q.RunID != "" && q.Decision != "" {
		return nil, errSessionModelPolicy
	}
	mode := accessMode(q.Permission)
	if q.Permission != "" && mode == "" {
		return nil, core.ErrInvalid
	}
	rec, err := h.manager.ChangeSession(ctx, e, app.SessionChange{
		WorkspaceID: q.WorkspaceID, SessionID: q.SessionID, RunID: q.RunID, Version: q.Version,
		ModelID: q.ModelID, ReasoningEffort: q.ReasoningEffort, ReferenceMode: q.Mode,
		Mode: mode, Confirmed: q.Decision == "confirm",
	})
	switch {
	case errors.Is(err, settings.ErrConflict):
		return nil, err
	case errors.Is(err, core.ErrConflict):
		return nil, errSessionModelConflict
	case q.RunID != "" && errors.Is(err, core.ErrBusy):
		return nil, errSessionModelBusy
	case err != nil:
		return nil, modelError(err)
	}
	fields := h.models().sessionFields(rec.Session)
	fields["id"], fields["sessionVersion"] = rec.Session.ID, rec.Session.Version
	if rec.Run.RunID != "" {
		fields["runID"], fields["runVersion"] = rec.Run.RunID, rec.Run.RunVersion
	}
	return fields, nil
}
