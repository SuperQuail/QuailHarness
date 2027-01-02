// Package workbench exposes the trusted local React client over authenticated loopback.
package workbench

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
	"github.com/superquail/quailharness/internal/startuptrace"
)

// Options are host capabilities, never derived from browser requests.
type Options struct {
	DataDir, Dist    string
	Demo, Write, SSH bool
	// DisableSSH is a hard host ceiling. Only a native window can opt in at runtime.
	DisableSSH              bool
	AutoApprove, FullAccess bool
	// DisableModelsDev keeps isolated hosts entirely offline for public metadata.
	DisableModelsDev bool
	// DesktopPermissions lets the trusted native shell offer all local
	// session modes unless an explicit launch limit was supplied.
	DesktopPermissions bool
	PickDirectory      func() (string, error)
	// Assets are the trusted React build files (index.html, app.js, app.css).
	// When non-nil the host serves them directly and never touches Dist.
	Assets fs.FS
	// SSHRunners contains only the native desktop's bundled Linux executables.
	SSHRunners fs.FS
	// Window forwards one allow-listed native action to the window host. When
	// nil, every window request is denied.
	Window func(action, section string) error
	// ExitDecision receives only a reply to a native window's one-time challenge.
	ExitDecision func(context.Context, string, string) (bool, error)
	// DownloadUpdate accepts only the native main document's current grant.
	DownloadUpdate func(string) error
	// CaptureAudio streams mono 16 kHz PCM16 to the main desktop document.
	// Starting requires foreground activation and a document-specific key.
	CaptureAudio func(context.Context, string, func([]byte) error) error
}
type host struct {
	boot          *hostStartup
	revision      atomic.Int64
	changes       stateJournal
	life          context.Context
	dataDir       string
	pickDirectory func() (string, error)
	manager       *catalog.Manager
	bot           *bot.Service
	window        func(action, section string) error
	exitDecision  func(context.Context, string, string) (bool, error)
	startUpdate   func(string) error
	captureAudio  func(context.Context, string, func([]byte) error) error
	settings      *settings.Store
	mode          core.AccessMode
	label         string
	demo          bool
	ssh           bool
	sshDisabled   bool
	sshRunners    fs.FS
	sshMu         sync.RWMutex
	sshActions    sync.Mutex
	sshLogins     map[string]*pendingSSHLogin
	sshInstalls   map[string]*pendingSSHInstall
	sshAttempts   map[sshDestination]sshAttempt
	sshGrants     map[string]sshGrant
	sshWatches    map[*sshWatch]struct{}
	sshRevision   atomic.Int64
	fallback      core.LanguageModel
	bindFallback  func(func() error) core.LanguageModel
	fallbackID    string
	mu            sync.RWMutex
	online        sync.Map
	ownership     sync.RWMutex
	tickets       sync.Map
	restores      sync.Map
	jobs          sync.Map
}

// accessCeiling sets the engine's maximum tool set. New sessions still use
// sessionDefaults, and Bot, SSH and manual terminal access remain sandboxed.
func (o Options) accessCeiling() core.AccessMode {
	switch {
	case o.FullAccess:
		return core.FullAccess
	case o.AutoApprove:
		return core.AutoApprove
	case o.Write:
		return core.WorkspaceWrite
	case o.DesktopPermissions && o.Window != nil:
		return core.FullAccess
	default:
		return core.ReadOnly
	}
}

// Serve calls launch once with the secret fragment URL. Do not log it.
func Serve(ctx context.Context, o Options, launch func(string) error) error {
	if launch == nil || o.AutoApprove && o.FullAccess || o.DesktopPermissions && o.Window == nil {
		return core.ErrInvalid
	}
	if o.Dist == "" {
		o.Dist = "dist"
	}
	assets := o.Assets
	if assets == nil {
		root, err := os.OpenRoot(o.Dist)
		if err != nil {
			return err
		}
		defer root.Close()
		assets = root.FS()
	}
	var bind func(func() error) core.LanguageModel
	lm, id, label, err := loadFallback(o.Demo, &bind)
	if err != nil {
		return err
	}
	if err := privateDir(o.DataDir); err != nil {
		return err
	}
	life, stop := context.WithCancel(ctx)
	defer stop()
	h := &host{mode: o.accessCeiling(), label: label, ssh: o.SSH && !o.DisableSSH, sshDisabled: o.DisableSSH, window: o.Window, exitDecision: o.ExitDecision, demo: o.Demo, fallback: lm, fallbackID: id, bindFallback: bind,
		life: life, dataDir: o.DataDir, pickDirectory: o.PickDirectory, captureAudio: o.CaptureAudio, startUpdate: o.DownloadUpdate}
	// Revisions are safe JS integers. Reject cursors from previous launches.
	h.revision.Store(time.Now().UnixMicro())
	if !o.Demo && lm != nil {
		h.fallbackID = "env/" + routeID(id, "environment", "openai", os.Getenv("QH_ENDPOINT"), id, true)
	}
	cfg := catalog.Config{DataDir: o.DataDir, Engine: h.engineConfig(), WindowsShell: h.windowsShell, LocalPreferences: h.localPreferences}
	if !o.DisableSSH && (o.SSH || o.Window != nil) {
		if o.Window != nil {
			h.sshRunners = o.SSHRunners
		}
		cfg.RequireTransport = true
		cfg.RemotePolicy = h.sshPolicy
		cfg.ConnectionChanged = h.sshChanged
		cfg.Remote = h.dialSSH
	}
	h.manager, err = catalog.Open(life, cfg)
	if err != nil {
		return err
	}
	startuptrace.Mark("catalog_ready")
	defer h.manager.Close()
	h.boot = newHostStartup()
	defer func() {
		stop()
		h.shutdownServices()
	}()
	// Only begin background work after the private directory, catalog lock,
	// trusted assets and listener have all been validated. Launch may itself
	// perform requests, so start the workers before invoking it.
	return serveAssets(life, assets, func(link string) error {
		h.boot.workers.Go(func() { h.prepareServices(o) })
		return launch(link)
	}, h.call)
}

// Interactive terminal, checkout and Bot operations never inherit the
// unsandboxed command privileges of an explicitly elevated local session.
func (h *host) allowsWrite() bool {
	return h.mode == core.WorkspaceWrite || h.mode == core.AutoApprove || h.mode == core.FullAccess
}
func (h *host) targets(ctx context.Context) ([]bot.Target, error) {
	// The target grant identifies host authority. A new-session preference
	// narrows the dispatch request without invalidating existing receipts.
	mode := app.LimitAccess(h.mode, core.WorkspaceWrite)
	ws, err := h.manager.ListWorkspaces(ctx)
	if err != nil {
		return nil, err
	}
	projects, err := h.manager.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, p := range projects {
		names[p.ID] = p.Name
	}
	out := make([]bot.Target, 0, len(ws))
	for _, w := range ws {
		actions := []string{"view", "preview", "dispatch", "append", "cancel", "takeover", "handback"}
		access := mode
		if w.Host != "" {
			c := h.manager.Connection(w.ID)
			if route, ok := ctx.Value(botRouteKey{}).(botSelection); ok && h.authorizeSSHRoute(w, c.Epoch, route.pin) != nil {
				continue
			}
			access = core.ReadOnly
			actions = []string{"view"}
			if h.sshAvailable(c) {
				access = app.LimitAccess(mode, c.Access)
				actions = []string{"view", "cancel"}
				if c.State == catalog.Ready && h.sshBotDispatchable(ctx, w, c.Epoch) {
					actions = append(actions, "preview", "dispatch", "append", "takeover", "handback")
				}
			}
		}
		out = append(out, bot.Target{ID: w.ID, ProjectID: w.ProjectID, ProjectName: names[w.ProjectID], Name: w.Name, Root: w.Root, Host: w.Host, Generation: fmt.Sprintf("%s/%s/%d", w.NodeID, w.Identity, w.Version), Grant: string(access), Mode: access, Actions: actions})
	}
	return out, nil
}

// Only explicit user actions may initiate an SSH connection.
func (h *host) available(ctx context.Context, id string) (catalog.Workspace, error) {
	w, err := h.manager.Workspace(ctx, id)
	if err != nil {
		return w, err
	}
	if w.Host != "" {
		if !h.sshAvailable(h.manager.Connection(w.ID)) {
			return w, core.ErrDenied
		}
	}
	return w, nil
}
func (h *host) engine(ctx context.Context, id string) (*app.Engine, error) {
	if engines, ok := ctx.Value(stateEngines{}).(map[string]*app.Engine); ok {
		if e := engines[id]; e != nil {
			// A scoped local operation may supply an engine without a catalog.
			if h.manager != nil {
				w, err := h.available(ctx, id)
				if err != nil {
					return nil, err
				}
				if w.Host != "" {
					if current, ok := h.online.Load(id); !ok || current != e {
						return nil, core.ErrDenied
					}
				}
			}
			return e, nil
		}
		return nil, core.ErrNotFound
	}
	w, err := h.available(ctx, id)
	if err != nil {
		return nil, err
	}
	e, err := h.manager.Engine(ctx, id)
	if w.Host == "" && err == nil {
		h.online.Store(id, e)
	}
	return e, err
}

func (h *host) call(ctx context.Context, q request, emit func(object) error) (object, error) {
	if err := h.waitServices(ctx, q.Op); err != nil {
		return nil, err
	}
	switch q.Op {
	case "watchState":
		return nil, h.watchState(ctx, q.After, emit)
	case "bootstrap":
		return h.bootstrap(ctx)
	case "startupMark":
		if !startuptrace.MarkFrontend(q.Name) {
			return nil, core.ErrInvalid
		}
		return nil, nil
	case "workspaceSessions":
		return h.workspaceSessions(ctx, q)
	case "searchSessions":
		return h.searchSessions(ctx, q)
	case "botSnapshot":
		return h.botSnapshot(ctx, q)
	case "pickDirectory":
		if h.pickDirectory == nil {
			return nil, core.ErrDenied
		}
		root, err := h.pickDirectory()
		if err != nil {
			return nil, errWindow
		}
		return object{"root": root}, nil
	case "sshHosts", "sshEnable", "sshLogin", "sshLogout", "sshInstall", "sshAccess", "sshAuthorize", "sshOperations", "disconnect", "reconnect", "sshReconcile":
		return h.sshAction(ctx, q)
	case "botControl":
		return h.botControl(ctx, q)
	case "botStream":
		return h.botStream(ctx, q, emit)
	case "open":
		if q.Host != "" {
			return h.sshAction(ctx, q)
		}
		if q.Permission != "" || q.Decision != "" || q.SSHLoginID != "" || q.Login != nil {
			return nil, core.ErrInvalid
		}
		w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{ProjectID: q.ProjectID, Name: q.Name, Root: q.Root, Host: q.Host})
		if err != nil {
			return nil, err
		}
		defer h.publish(stateChange{kind: "workspace.updated", workspaceID: w.ID, projectID: w.ProjectID})

		return object{"id": w.ID, "workspaceID": w.ID, "projectID": w.ProjectID}, nil
	case "renameProject", "setDefault":
		var err error
		if q.Op == "renameProject" {
			err = h.manager.RenameProject(ctx, q.ProjectID, q.Name, q.Version)
		} else {
			err = h.manager.SetDefault(ctx, q.ProjectID, q.WorkspaceID, q.Version)
		}
		if err == nil {
			h.publish(stateChange{kind: "project.updated", projectID: q.ProjectID})
		}
		return nil, err
	case "bot":
		// These literal user commands can change ownership just like Control.
		if fields := strings.Fields(q.Text); q.WorkspaceID == "" && len(fields) == 2 && (fields[0] == "接手" || fields[0] == "交还") {
			h.ownership.Lock()
			defer h.ownership.Unlock()
		}
		r, err := h.bot.Send(ctx, bot.Request{Key: q.Key, Text: q.Text, WorkspaceID: q.WorkspaceID, Mode: h.sessionMode()})
		if err != nil {
			return nil, err
		}
		out := object{"text": r.Text, "items": items(r.Items)}
		if len(r.Delete) > 0 {
			out["deleteIDs"] = h.candidates(ctx, r.Delete)
		}
		return out, nil
	case "window":
		return h.windowAction(q.Action, q.Section)
	case "desktopUpdate":
		if h.demo || h.window == nil || h.startUpdate == nil || q.Key == "" || len(q.Key) > 64 {
			return nil, core.ErrDenied
		}
		if err := h.startUpdate(q.Key); err != nil {
			return nil, errWindow
		}
		return object{"ok": true}, nil
	case "windowDecision":
		if h.window == nil || h.exitDecision == nil {
			return nil, core.ErrDenied
		}
		if q.Key == "" || len(q.Key) > 64 || q.Section != "" || q.Action != "" {
			return nil, core.ErrInvalid
		}
		switch q.Decision {
		case "confirm", "cancel", "saved", "blocked":
			ok, err := h.exitDecision(ctx, q.Key, q.Decision)
			if err != nil {
				return nil, errWindow
			}
			return object{"ok": ok}, nil
		}
		return nil, core.ErrInvalid
	case "settingsGet":
		return h.settingsGet(ctx)
	case "inspectEnvironment":
		return h.inspectEnvironment(ctx)
	case "settingsSave":
		if err := h.checkTrustedChange(ctx, &q); err != nil {
			return nil, err
		}
		if err := h.checkDefaultPermission(q); err != nil {
			return nil, err
		}
		return h.settingsSave(ctx, q.Version, q.Document, q.Secrets)
	case "settingsSignIn", "settingsSignOut":
		return h.settingsAccount(ctx, q)
	case "settingsDiscover":
		return h.settingsDiscover(ctx, q)
	case "settingsModelHints":
		return h.settingsModelHints(ctx, q)
	case "transcribe", "speak", "memorySearch":
		return h.media(ctx, q)
	case "captureAudio":
		return nil, h.microphone(ctx, q, emit)
	case "control":
		return h.control(ctx, q)
	case "deletePreview":
		return h.preview(ctx, q.Targets)
	case "deleteConfirm":
		return h.confirm(ctx, q)
	case "inspect", "terminal":
		return h.runnerAction(ctx, q)
	case "create", "renameSession", "fileReadGrants", "revokeFileRead", "sessionOptions", "compact", "messages", "messageImage", "reasoningDetail", "agentDetail", "send", "runControl", "agentControl", "approvalInfo", "approval", "watch", "watchAgent":
		// Only these explicit operations may acquire a workspace engine.
	default:
		return nil, core.ErrInvalid
	}
	if q.watchesRun() && (q.WorkspaceID == "" || q.SessionID == "" || q.RunID == "" || emit == nil || q.Op == "watchAgent" && q.TaskID == "") {
		return nil, core.ErrInvalid
	}
	e, err := h.engine(ctx, q.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if h.manager != nil && (q.watchesRun() || sshDispatch(q)) {
		if epoch := h.manager.Connection(q.WorkspaceID).Epoch; epoch > 0 {
			if q.watchesRun() {
				var release func()
				ctx, emit, release, err = h.bindSSHWatch(ctx, q.WorkspaceID, epoch, e, emit)
				if err != nil {
					return nil, err
				}
				defer release()
			} else if err := h.checkSSHDispatch(ctx, q.WorkspaceID, e); err != nil {
				return nil, err
			}
		}
	}
	switch q.Op {
	case "create":
		cfg := app.SessionConfig{ID: newID(), Scope: q.WorkspaceID, Title: q.Title}
		s, err := e.Sessions().Create(ctx, cfg)
		if err != nil {
			return nil, err
		}
		h.publish(stateChange{kind: "session.created", workspaceID: q.WorkspaceID, sessionID: s.ID})
		return object{"id": s.ID}, nil
	case "renameSession":
		s, err := h.activitySession(ctx, e, q)
		if err != nil {
			return nil, err
		}
		if _, err := s.Rename(ctx, q.Name, app.Expect(q.Version)); err != nil {
			return nil, err
		}
		h.publish(stateChange{kind: "session.updated", workspaceID: q.WorkspaceID, sessionID: s.ID})
		return object{"id": s.ID, "title": s.Title, "sessionVersion": s.Version}, nil
	case "fileReadGrants", "revokeFileRead":
		session, err := e.Sessions().Get(ctx, q.SessionID)
		if err != nil {
			return nil, err
		}
		if session.Scope != q.WorkspaceID {
			if err := h.waitBot(ctx); err != nil {
				return nil, err
			}
			h.ownership.RLock()
			defer h.ownership.RUnlock()
			items, err := h.bot.List(context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{q.WorkspaceID: e}))
			if err != nil {
				return nil, err
			}
			owned := false
			for _, item := range items {
				if item.ProjectID == session.Scope && item.WorkspaceID == q.WorkspaceID && item.SessionID == session.ID && item.Owner == "user" {
					owned = true
					break
				}
			}
			if !owned {
				return nil, core.ErrDenied
			}
		}
		if q.Op == "revokeFileRead" {
			if q.Decision != "confirm" {
				return nil, core.ErrDenied
			}
			if err = e.RevokeFileRead(ctx, q.SessionID, q.ItemID); err != nil {
				return nil, err
			}
		}
		grants, err := e.FileReadGrants(ctx, q.SessionID)
		return object{"grants": grants}, err
	case "sessionOptions":
		result, err := h.sessionOptions(ctx, e, q)
		if err == nil {
			h.publish(stateChange{kind: "session.updated", workspaceID: q.WorkspaceID, sessionID: q.SessionID})
		}
		return result, err
	case "compact":
		result, err := h.compactSession(ctx, e, q)
		if err == nil {
			h.publish(stateChange{kind: "session.updated", workspaceID: q.WorkspaceID, sessionID: q.SessionID})
		}
		return result, err
	case "messages":
		return h.sessionMessages(ctx, e, q)
	case "messageImage":
		return messageImage(ctx, e, q)
	case "reasoningDetail":
		return h.reasoningDetail(ctx, e, q)
	case "agentDetail":
		return h.agentDetail(ctx, e, q)
	case "send", "runControl", "agentControl":
		return h.direct(ctx, e, q)
	case "approvalInfo", "approval":
		return h.approval(ctx, e, q)
	case "watch", "watchAgent":
		return nil, h.watchRun(ctx, e, q, emit)
	}
	return nil, core.ErrInvalid
}
