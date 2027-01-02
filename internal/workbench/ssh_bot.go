package workbench

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

// A durable intent spans more time than its RPC. A catalog read may hide
// dispatch temporarily, but must never reclassify a live operation as lost.
func (h *host) sshBotDispatchable(ctx context.Context, w catalog.Workspace, epoch int64) bool {
	v, _ := h.online.Load(w.ID)
	e, ok := v.(*app.Engine)
	if !ok || e == nil {
		return false
	}
	pending, err := e.RemotePending(ctx)
	if err != nil || pending {
		return false
	}
	current, ok := h.online.Load(w.ID)
	return ok && current == e && h.authorizeSSHRoute(w, epoch, h.models().selected) == nil
}

// The Bot's local view includes unavailable workspaces. Its private model
// catalog must exclude their names and the corresponding historical tasks.
// Keep only the fields defined by app/bot/decision.go, never file contents.
func (b *botChat) botDestination(ctx context.Context, pin string, req *core.Request) (core.LanguageModel, string, error) {
	type destination struct{ ID, Name, ProjectID string }
	type task struct {
		Number                    int
		WorkspaceID, State, Owner string
	}
	type disclosure struct {
		w     catalog.Workspace
		epoch int64
	}
	disclosed := map[string]disclosure{}
	key := b.botHistoryKey(pin)
	const marker = "\nAuthorized catalog: "
	for i, block := range req.Instructions {
		if block.ID != "global-bot" {
			continue
		}
		prefix, raw, ok := strings.Cut(block.Content, marker)
		if !ok {
			continue
		}
		var list struct {
			Targets []destination
			Tasks   []task
		}
		if b.manager == nil || json.Unmarshal([]byte(raw), &list) != nil {
			return nil, "", errSSHOutbound
		}
		ws, err := b.manager.ListWorkspaces(ctx)
		if err != nil {
			return nil, "", err
		}
		byID := make(map[string]catalog.Workspace, len(ws))
		for _, w := range ws {
			byID[w.ID] = w
		}
		allowed := func(id string) bool {
			w, ok := byID[id]
			if !ok {
				return false
			}
			if w.Host == "" {
				return true
			}
			c := b.manager.Connection(id)
			if b.authorizeSSHRoute(w, c.Epoch, pin) != nil {
				return false
			}
			disclosed[id] = disclosure{w, c.Epoch}
			return true
		}
		list.Targets = slices.DeleteFunc(list.Targets, func(d destination) bool { return !allowed(d.ID) })
		list.Tasks = slices.DeleteFunc(list.Tasks, func(t task) bool { return !allowed(t.WorkspaceID) })
		clean, err := json.Marshal(list)
		if err != nil {
			return nil, "", err
		}
		req.Instructions = slices.Clone(req.Instructions)
		req.Instructions[i].Content = prefix + marker + string(clean)
	}
	if len(disclosed) == 0 {
		model, err := (hostModels{b.host}).ResolveModel(ctx, pin)
		return model, key, err
	}
	check := func(route string) error {
		if route != pin || key != b.botHistoryKey(pin) {
			return errSSHOutbound
		}
		for _, d := range disclosed {
			if err := b.authorizeSSHRoute(d.w, d.epoch, pin); err != nil {
				return err
			}
		}
		return nil
	}
	// A reply influenced by a remote catalog is never replayed in a later
	// unscoped request, even on the same model route.
	model, err := b.checkedPolicy(check).ResolveModel(ctx, pin)
	return model, key + "\x00" + newID(), modelError(err)
}
