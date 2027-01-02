package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func botDispatch(item, text string, mode core.AccessMode) BotSession {
	return BotSession{
		ItemID:      item,
		Principal:   "one",
		SourceKey:   "turn-1",
		WorkspaceID: "web",
		Generation:  "gen-1",
		Grant:       "grant-1",
		Scope:       "pay",
		Title:       "task",
		Text:        text,
		Mode:        mode,
	}
}

func TestBotSessionUsesSettings(t *testing.T) {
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
	settings.set(SessionConfig{ModelID: "settings/model", Mode: core.ReadOnly, Toolset: toolset.ReadOnly(), MainToolset: toolset.ReadOnly()})
	e := mustOpen(t, Config{
		Model:           record("engine"),
		Models:          ModelMap{"settings/model": record("settings")},
		Mode:            core.WorkspaceWrite,
		Toolset:         toolset.Coding(),
		Root:            t.TempDir(),
		SessionDefaults: settings.defaults,
	})
	run, err := e.StartBotSession(ctx, botDispatch("item-1", "inspect the code", core.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	session, err := read[sessionRow](ctx, e, "sessions", run.SessionID)
	if err != nil || session.ModelID != "settings/model" || session.AccessMode != core.ReadOnly {
		t.Fatal(session, err)
	}
	if !containsTool(session.Allowed, "read_file") || containsTool(session.Allowed, "write_file") {
		t.Fatalf("bot session tools %v", session.Allowed)
	}
	if !slices.Equal(session.Main, session.Allowed) {
		t.Fatalf("bot main tools %v outside %v", session.Main, session.Allowed)
	}
	// A Bot target is a new session too, so it carries the creation marker that
	// batch deletion compares against a manual session.
	incarnation, err := read[string](ctx, e, incarnationBucket, run.SessionID)
	if err != nil || incarnation == "" {
		t.Fatalf("missing incarnation marker: %q, %v", incarnation, err)
	}
	if manual := mustCreate(t, e, SessionConfig{}); func() string {
		marker, err := read[string](ctx, e, incarnationBucket, manual.ID)
		if err != nil {
			t.Fatal(err)
		}
		return marker
	}() == "" {
		t.Fatal("manual session lost its marker")
	}
	task, err := read[taskRow](ctx, e, "tasks", run.TaskID)
	if err != nil || task.ModelID != "settings/model" || task.Mode != core.ReadOnly || containsTool(task.Tools, "write_file") {
		t.Fatal(task, err)
	}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Succeeded" || result.Text != "settings" {
		t.Fatal(result, err)
	}
	mu.Lock()
	first := seen[0]
	mu.Unlock()
	if offersWrite(first) || !toolOffered(first, "read_file") {
		t.Fatalf("bot run offered tools outside the settings: %v", first.Tools)
	}
	if lease, err := e.Lease(ctx, run.TaskID); err != nil || lease.Mode != core.ReadOnly {
		t.Fatal(lease, err)
	}
	// The Bot session keeps its record when the settings change later.
	settings.set(SessionConfig{Mode: core.WorkspaceWrite, Toolset: toolset.Coding()})
	if kept, err := read[sessionRow](ctx, e, "sessions", run.SessionID); err != nil || kept.ModelID != "settings/model" || kept.AccessMode != core.ReadOnly {
		t.Fatal(kept, err)
	}
}

// A repeated dispatch replays its own receipt: it neither reads the current
// settings and policy again nor starts a second model call.
func TestBotSessionReplayIgnoresCurrentSettings(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	settings := &sessionSettings{}
	settings.set(SessionConfig{ModelID: "settings/model", Mode: core.ReadOnly, Toolset: toolset.ReadOnly()})
	e := mustOpen(t, Config{
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			calls.Add(1)
			return core.Reply{Text: "engine"}, nil
		}),
		Models: ModelMap{"settings/model": core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			calls.Add(1)
			return core.Reply{Text: "settings"}, nil
		})},
		Mode:            core.WorkspaceWrite,
		Toolset:         toolset.Coding(),
		Root:            t.TempDir(),
		SessionDefaults: settings.defaults,
	})
	in := botDispatch("item-1", "inspect the code", core.ReadOnly)
	run, err := e.StartBotSession(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	before, consulted := calls.Load(), settings.calls.Load()

	// Both the settings and the scope policy move on after the dispatch.
	settings.set(SessionConfig{Mode: core.WorkspaceWrite, Toolset: toolset.Coding()})
	if _, err = e.Policy().Set(ctx, "pay", core.ReadOnly); err != nil {
		t.Fatal(err)
	}
	replay, err := e.StartBotSession(ctx, in)
	if err != nil || replay != run {
		t.Fatalf("replay %+v, %v; want %+v", replay, err, run)
	}
	if settings.calls.Load() != consulted {
		t.Fatal("replay read the current settings again")
	}
	page, err := e.Sessions().List(ctx, "", Page{})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("replay created a session: %v, %v", page, err)
	}
	if list, err := e.Tasks().List(ctx, run.ID); err != nil || len(list) != 1 {
		t.Fatalf("replay created a task: %v, %v", list, err)
	}
	if calls.Load() != before {
		t.Fatalf("replay made another model call: %d -> %d", before, calls.Load())
	}
	// A different request behind the same item is still a conflict.
	if _, err = e.StartBotSession(ctx, botDispatch("item-1", "something else", core.ReadOnly)); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("changed replay: %v", err)
	}
}

// Read-only settings can never be raised by a Bot dispatch that asks to write.
func TestBotSessionSettingsDenyWrite(t *testing.T) {
	ctx := integrationContext(t)
	settings := &sessionSettings{}
	settings.set(SessionConfig{Mode: core.ReadOnly, Toolset: toolset.Coding()})
	e := mustOpen(t, Config{Model: answerModel("ok"), Mode: core.WorkspaceWrite, Toolset: toolset.Coding(), Root: t.TempDir(), SessionDefaults: settings.defaults})
	in := botDispatch("item-1", "change the button", core.WorkspaceWrite)
	if _, err := e.StartBotSession(ctx, in); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("write dispatch under read-only settings: %v", err)
	}
	page, err := e.Sessions().List(ctx, "", Page{})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("refused dispatch created a session: %v, %v", page, err)
	}
	// The refusal wrote no receipt, so the same item can run once the settings
	// allow writing.
	settings.set(SessionConfig{Mode: core.WorkspaceWrite, Toolset: toolset.Coding()})
	run, err := e.StartBotSession(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	if lease, err := e.Lease(ctx, run.TaskID); err != nil || lease.Mode != core.WorkspaceWrite {
		t.Fatal(lease, err)
	}
}
