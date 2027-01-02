package workbench

import (
	"context"

	"github.com/superquail/quailharness/app"
)

func (h *host) titleSession(s *app.Session, q request, runID string, before int64) {
	life := h.life
	if life == nil {
		life = context.Background()
	}
	config := h.titleConfig
	if h.manager != nil {
		w, err := h.manager.Workspace(life, q.WorkspaceID)
		if err != nil {
			return
		}
		if w.Host != "" {
			epoch := h.manager.Connection(w.ID).Epoch
			config = func() app.TitleConfig { cfg := h.titleConfig(); cfg.Models = h.sshPolicy(w, epoch); return cfg }
		}
	}
	// Send is already committed. A title failure cannot turn it into a retry.
	_ = s.AutoTitle(life, app.TitleRequest{
		WorkspaceID: q.WorkspaceID, RunID: runID, BeforeVersion: before,
		Text: q.Text, Config: config,
	})
}

func (h *host) titleConfig() app.TitleConfig {
	store := h.store()
	if h.demo || store == nil {
		return app.TitleConfig{}
	}
	snap := store.Snapshot()
	catalog := snap.Document.Catalog
	return app.TitleConfig{
		ToolModelID: h.catalog(catalog).pins[catalog.ToolModel],
		Version:     snap.Version,
		Models:      hostModels{h},
		Current: func(version int64) bool {
			return h.store() == store && store.Snapshot().Version == version
		},
	}
}
