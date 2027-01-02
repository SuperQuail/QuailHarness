package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

// sessionSettings stands in for the host settings the desktop app will inject.
// The value can change between creations, and calls counts how often the engine
// consulted it, so a test can prove that a replay never reads the policy again.
type sessionSettings struct {
	mu    sync.Mutex
	d     SessionConfig
	err   error
	calls atomic.Int32
}

func (s *sessionSettings) defaults(_ context.Context, _ string) (SessionConfig, error) {
	s.calls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d, s.err
}

func (s *sessionSettings) set(d SessionConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d = d
}

func toolOffered(r core.Request, names ...string) bool {
	for _, name := range names {
		if !slices.ContainsFunc(r.Tools, func(d core.ToolDef) bool { return d.Ref.Name == name }) {
			return false
		}
	}
	return true
}

func answerModel(text string) core.ModelFunc {
	return func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: text}, nil
	}
}

// A host that injects no settings, or settings without a permission value, must
// keep a new session writable exactly as before.
func TestSessionSettingsInheritEnginePermission(t *testing.T) {
	for _, tc := range []struct {
		name     string
		inject   bool
		mode     core.AccessMode
		defaults core.AccessMode
	}{
		{"no callback", false, core.WorkspaceWrite, ""},
		{"empty default mode", true, core.WorkspaceWrite, ""},
		{"auto approve host", true, core.AutoApprove, ""},
		{"full access host", false, core.FullAccess, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := integrationContext(t)
			settings := &sessionSettings{}
			settings.set(SessionConfig{Mode: tc.defaults})
			cfg := Config{Model: answerModel("ok"), Mode: tc.mode, Toolset: toolset.Coding(), Root: t.TempDir()}
			if tc.inject {
				cfg.SessionDefaults = settings.defaults
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{})
			row, err := read[sessionRow](ctx, e, "sessions", s.ID)
			if err != nil || row.AccessMode != tc.mode {
				t.Fatalf("session mode %q, %v; want %q", row.AccessMode, err, tc.mode)
			}
			if res, err := s.Chat(ctx, "write"); err != nil || res.Text != "ok" {
				t.Fatal(res, err)
			} else if run, err := e.Runs().Status(ctx, res.RunID); err != nil {
				t.Fatal(err)
			} else if lease, err := e.Lease(ctx, run.TaskID); err != nil || lease.Mode != tc.mode {
				t.Fatalf("lease mode %q, %v; want %q", lease.Mode, err, tc.mode)
			}
		})
	}
}

func TestSessionSettingsShapeNewSession(t *testing.T) {
	ctx := integrationContext(t)
	var mu sync.Mutex
	var seen []core.Request
	record := func(text string) core.ModelFunc {
		return func(_ context.Context, r core.Request) (core.Reply, error) {
			mu.Lock()
			seen = append(seen, r)
			mu.Unlock()
			return core.Reply{Text: text}, nil
		}
	}
	settings := &sessionSettings{}
	settings.set(SessionConfig{ModelID: "settings/model", Mode: core.ReadOnly, Toolset: toolset.ReadOnly()})
	e := mustOpen(t, Config{
		Model:           record("engine"),
		Models:          ModelMap{"settings/model": record("settings")},
		Mode:            core.WorkspaceWrite,
		Toolset:         toolset.Coding(),
		Root:            t.TempDir(),
		SessionDefaults: settings.defaults,
	})
	s := mustCreate(t, e, SessionConfig{})
	if s.ModelID != "settings/model" {
		t.Fatalf("session model %q", s.ModelID)
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || row.AccessMode != core.ReadOnly {
		t.Fatal(row, err)
	}
	if !containsTool(row.Allowed, "read_file") || containsTool(row.Allowed, "write_file") || containsTool(row.Allowed, "exec_command") {
		t.Fatalf("session tools %v", row.Allowed)
	}
	res, err := s.Chat(ctx, "inspect")
	if err != nil || res.Text != "settings" {
		t.Fatal(res, err)
	}
	mu.Lock()
	first := seen[len(seen)-1]
	mu.Unlock()
	if offersWrite(first) {
		t.Fatalf("read-only settings session offered a write tool: %v", first.Tools)
	}

	// A later settings change only shapes new sessions.
	settings.set(SessionConfig{Mode: core.WorkspaceWrite, Toolset: toolset.Coding()})
	kept, err := e.Session(ctx, s.ID)
	if err != nil || kept.ModelID != "settings/model" {
		t.Fatal(kept, err)
	}
	again, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || again.AccessMode != core.ReadOnly || !slices.Equal(again.Allowed, row.Allowed) || again.ModelID != row.ModelID {
		t.Fatal(again, err)
	}
	res, err = kept.Chat(ctx, "again")
	if err != nil || res.Text != "settings" {
		t.Fatal(res, err)
	}
	run, err := e.Runs().Status(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if lease, err := e.Lease(ctx, run.TaskID); err != nil || lease.Mode != core.ReadOnly {
		t.Fatal(lease, err)
	}
	fresh := mustCreate(t, e, SessionConfig{})
	if fresh.ModelID != "host" {
		t.Fatalf("new session model %q", fresh.ModelID)
	}
	freshRow, err := read[sessionRow](ctx, e, "sessions", fresh.ID)
	if err != nil || freshRow.AccessMode != core.WorkspaceWrite || !containsTool(freshRow.Allowed, "write_file") {
		t.Fatal(freshRow, err)
	}
	if res, err := fresh.Chat(ctx, "write"); err != nil || res.Text != "engine" {
		t.Fatal(res, err)
	}
}

// A run that is already executing keeps the model, mode and tools it started
// with while the host settings change underneath it.
func TestSessionSettingsDoNotSwitchRunningTask(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	settings := &sessionSettings{}
	settings.set(SessionConfig{ModelID: "settings/model"})
	e := mustOpen(t, Config{
		Model:           core.ModelFunc(calls.generate),
		Models:          ModelMap{"settings/model": core.ModelFunc(calls.generate)},
		Mode:            core.WorkspaceWrite,
		Toolset:         toolset.Coding(),
		Root:            t.TempDir(),
		SessionDefaults: settings.defaults,
	})
	s := mustCreate(t, e, SessionConfig{})
	run, err := s.Send(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	call := calls.next(t, ctx, false)
	if !offersWrite(call.req) {
		t.Fatalf("setup expected a writable request: %v", call.req.Tools)
	}
	settings.set(SessionConfig{Mode: core.ReadOnly, Toolset: toolset.None()})
	stored, err := read[taskRow](ctx, e, "tasks", run.TaskID)
	if err != nil || stored.ModelID != "settings/model" || stored.Mode != core.WorkspaceWrite || !containsTool(stored.Tools, "write_file") {
		t.Fatal(stored, err)
	}
	recorded, err := read[runRow](ctx, e, "runs", run.ID)
	if err != nil || recorded.ModelID != "settings/model" {
		t.Fatal(recorded, err)
	}
	call.answer <- core.Reply{Text: "finished"}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Succeeded" || result.Text != "finished" {
		t.Fatal(result, err)
	}
	if lease, err := e.Lease(ctx, run.TaskID); err != nil || lease.Mode != core.WorkspaceWrite {
		t.Fatal(lease, err)
	}
	// The next session does use the new settings.
	next := mustCreate(t, e, SessionConfig{})
	nextRow, err := read[sessionRow](ctx, e, "sessions", next.ID)
	if err != nil || nextRow.AccessMode != core.ReadOnly || len(nextRow.Allowed) != 0 {
		t.Fatal(nextRow, err)
	}
}

func TestSessionSettingsCannotWidenPermission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		engine    core.AccessMode
		defaults  core.AccessMode
		requested core.AccessMode
		want      core.AccessMode
	}{
		{"engine ceiling", core.ReadOnly, core.FullAccess, core.FullAccess, core.ReadOnly},
		{"default ceiling", core.FullAccess, core.ReadOnly, core.WorkspaceWrite, core.ReadOnly},
		{"caller inherits default", core.FullAccess, core.AutoApprove, "", core.AutoApprove},
		{"caller narrows", core.FullAccess, core.FullAccess, core.WorkspaceWrite, core.WorkspaceWrite},
		{"explicit caller mode", core.WorkspaceWrite, "", core.ReadOnly, core.ReadOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := integrationContext(t)
			settings := &sessionSettings{}
			settings.set(SessionConfig{Mode: tc.defaults, Toolset: toolset.Coding()})
			e := mustOpen(t, Config{Model: answerModel("ok"), Mode: tc.engine, Toolset: toolset.Coding(), Root: t.TempDir(), SessionDefaults: settings.defaults})
			s, err := e.Sessions().Create(ctx, SessionConfig{Mode: tc.requested})
			if err != nil {
				t.Fatal(err)
			}
			row, err := read[sessionRow](ctx, e, "sessions", s.ID)
			if err != nil || row.AccessMode != tc.want {
				t.Fatalf("session mode %q, %v; want %q", row.AccessMode, err, tc.want)
			}
			res, err := s.Chat(ctx, "hi")
			if err != nil {
				t.Fatal(err)
			}
			run, err := e.Runs().Status(ctx, res.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if lease, err := e.Lease(ctx, run.TaskID); err != nil || lease.Mode != tc.want {
				t.Fatalf("lease mode %q, %v; want %q", lease.Mode, err, tc.want)
			}
		})
	}
}

func TestSessionSettingsRejectInvalidMode(t *testing.T) {
	ctx := integrationContext(t)
	settings := &sessionSettings{}
	settings.set(SessionConfig{Mode: "root"})
	e := mustOpen(t, Config{Model: answerModel("ok"), Mode: core.WorkspaceWrite, Toolset: toolset.Coding(), Root: t.TempDir(), SessionDefaults: settings.defaults})
	if _, err := e.Sessions().Create(ctx, SessionConfig{}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("invalid default mode: %v", err)
	}
	settings.set(SessionConfig{})
	if _, err := e.Sessions().Create(ctx, SessionConfig{Mode: "root"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("invalid caller mode: %v", err)
	}
	if list, err := e.Sessions().List(ctx, "", Page{}); err != nil || len(list.Items) != 0 {
		t.Fatalf("rejected creation left a session: %v, %v", list, err)
	}
}

// Settings can only drop tools the engine does not offer; they never add one.
func TestSessionSettingsClampTools(t *testing.T) {
	ctx := integrationContext(t)
	settings := &sessionSettings{}
	settings.set(SessionConfig{Toolset: toolset.Coding(), MainToolset: toolset.Editor()})
	e := mustOpen(t, Config{Model: answerModel("ok"), Mode: core.WorkspaceWrite, Toolset: toolset.ReadOnly(), Root: t.TempDir(), SessionDefaults: settings.defaults})
	s := mustCreate(t, e, SessionConfig{})
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !containsTool(row.Allowed, "read_file") || containsTool(row.Allowed, "write_file") || containsTool(row.Allowed, "exec_command") {
		t.Fatalf("settings widened the session tools: %v", row.Allowed)
	}
	if !slices.Equal(row.Main, row.Allowed) {
		t.Fatalf("main tools %v outside session tools %v", row.Main, row.Allowed)
	}
}

// A session created with an explicit empty toolset works from zero, with no file
// tool and no role, even when the host settings prefer more tools.
func TestSessionConfigWithoutTools(t *testing.T) {
	for _, tc := range []struct {
		name   string
		inject bool
		engine toolset.Set
	}{
		{"no settings", false, toolset.Coding()},
		{"settings prefer tools", true, toolset.Coding()},
		{"engine without tools", false, toolset.None()},
		{"engine without tools and settings", true, toolset.None()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := integrationContext(t)
			var mu sync.Mutex
			var requests []core.Request
			model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
				mu.Lock()
				requests = append(requests, r)
				mu.Unlock()
				return core.Reply{Text: "zero"}, nil
			})
			cfg := Config{Model: model, Mode: core.WorkspaceWrite, Toolset: tc.engine, Root: t.TempDir()}
			if tc.inject {
				settings := &sessionSettings{}
				settings.set(SessionConfig{Toolset: toolset.Coding(), MainToolset: toolset.Editor(), Delegates: []Delegate{{Name: "auditor", When: "Check the change."}}})
				cfg.SessionDefaults = settings.defaults
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{Toolset: toolset.None()})
			row, err := read[sessionRow](ctx, e, "sessions", s.ID)
			if err != nil || len(row.Allowed) != 0 || len(row.Main) != 0 || len(row.Roles) != 0 {
				t.Fatalf("from-zero session: %+v, %v", row, err)
			}
			if res, err := s.Chat(ctx, "inspect"); err != nil || res.Text != "zero" {
				t.Fatal(res, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(requests) != 1 || len(requests[0].Tools) != 0 {
				t.Fatalf("from-zero session offered tools: %+v", requests)
			}
		})
	}
}

// Roles from the settings reach the new session and are limited by the engine
// ceiling, and a delegated child runs with that role's own configuration.
func TestSessionSettingsProvideRoles(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	settings := &sessionSettings{}
	settings.set(SessionConfig{
		Toolset:   toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Files),
		Delegates: []Delegate{{Name: "auditor", When: "Check the change for regressions.", Prompt: "Audit the change.", Mode: core.FullAccess, Toolset: toolset.Editor()}},
	})
	e := mustOpen(t, Config{
		Model:           core.ModelFunc(calls.generate),
		Mode:            core.WorkspaceWrite,
		Toolset:         toolset.Of(toolset.Delegation, toolset.ChildReport, toolset.Files, toolset.Edits, toolset.Commands),
		Root:            t.TempDir(),
		SessionDefaults: settings.defaults,
	})
	s := mustCreate(t, e, SessionConfig{})
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !containsTool(row.Allowed, "agent_spawn") || containsTool(row.Allowed, "write_file") || containsTool(row.Allowed, "exec_command") {
		t.Fatalf("session tools %v", row.Allowed)
	}
	auditor, ok := row.Roles["auditor"]
	if !ok || auditor.Mode != core.WorkspaceWrite {
		t.Fatalf("settings role %+v", row.Roles)
	}
	if !containsTool(auditor.Tools, "read_file") || containsTool(auditor.Tools, "write_file") {
		t.Fatalf("settings role tools %v", auditor.Tools)
	}
	if _, ok := row.Roles["default"]; !ok {
		t.Fatalf("missing default role: %+v", row.Roles)
	}

	run, err := s.Send(ctx, "parent request")
	if err != nil {
		t.Fatal(err)
	}
	parent := calls.next(t, ctx, false)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{ProfileID: auditor.ID, Task: "check"})
	if err != nil {
		t.Fatal(err)
	}
	childCall := calls.next(t, ctx, true)
	if guide := (prompt.Result{Instructions: childCall.req.Instructions}).Text(); !strings.Contains(guide, "Audit the change.") {
		t.Fatalf("child instructions lost the role prompt: %s", guide)
	}
	if !toolOffered(childCall.req, "read_file") || toolOffered(childCall.req, "write_file") {
		t.Fatalf("child tools %v", childCall.req.Tools)
	}
	childCall.answer <- core.Reply{Text: `{"summary":"audited"}`}
	if done, err := e.Agents().WaitAll(ctx, []string{child.ID}); err != nil || done[0].State != "Succeeded" {
		t.Fatal(done, err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "audited", "Succeeded")
}

// Reopening the store after the settings change never rewrites a stored session,
// and a missing callback stays compatible.
func TestSessionSettingsAfterReopen(t *testing.T) {
	ctx := integrationContext(t)
	data := t.TempDir()
	settings := &sessionSettings{}
	settings.set(SessionConfig{ModelID: "settings/model", Mode: core.ReadOnly, Toolset: toolset.ReadOnly()})
	record := func(text string) core.ModelFunc {
		return func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: text}, nil }
	}
	cfg := Config{
		Model:           record("engine"),
		Models:          ModelMap{"settings/model": record("settings")},
		Mode:            core.WorkspaceWrite,
		Toolset:         toolset.Coding(),
		Root:            t.TempDir(),
		DataDir:         data,
		SessionDefaults: settings.defaults,
	}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.SessionDefaults = nil
	reopened := mustOpen(t, cfg)
	kept, err := reopened.Session(ctx, s.ID)
	if err != nil || kept.ModelID != "settings/model" {
		t.Fatal(kept, err)
	}
	row, err := read[sessionRow](ctx, reopened, "sessions", s.ID)
	if err != nil || row.AccessMode != core.ReadOnly || containsTool(row.Allowed, "write_file") {
		t.Fatal(row, err)
	}
	res, err := kept.Chat(ctx, "after restore")
	if err != nil || res.Text != "settings" {
		t.Fatal(res, err)
	}
	// Without the callback a new session inherits the configured model and mode.
	fresh := mustCreate(t, reopened, SessionConfig{})
	if fresh.ModelID != "host" {
		t.Fatalf("new session model %q", fresh.ModelID)
	}
	if row, err := read[sessionRow](ctx, reopened, "sessions", fresh.ID); err != nil || row.AccessMode != core.WorkspaceWrite {
		t.Fatal(row, err)
	}
}
