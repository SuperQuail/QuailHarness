package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Hosts can own both stores independently. Closing an engine must leave the
// injected runtime store usable and never move the transcript into it.
type hostStore struct {
	Store
	closed atomic.Bool
}

func (s *hostStore) Close() error { s.closed.Store(true); return nil }

func TestHostAttachAndReopenUsesBoundSettingsAndExternalHistory(t *testing.T) {
	ctx := integrationContext(t)
	store := &hostStore{Store: NewMemoryStore()}
	transcript := []core.Message{{Role: "user", Text: "before"}, {Role: "assistant", Text: "earlier answer"}}
	var attaches, calls, commits atomic.Int32
	source := SessionSourceFunc(func(_ context.Context, id string) (SessionConfig, error) {
		if id != "ticket" || attaches.Add(1) != 1 {
			return SessionConfig{}, core.ErrDenied
		}
		return SessionConfig{Scope: "team", Title: "Question", ModelID: "selected"}, nil
	})
	primary := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{}, errors.New("unexpected fallback")
	})
	selected := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if len(req.Messages) != len(transcript)+1 || req.Messages[0].Text != "before" {
			return core.Reply{}, fmt.Errorf("history: %+v", req.Messages)
		}
		calls.Add(1)
		return core.Reply{Text: "answer " + req.Messages[len(req.Messages)-1].Text}, nil
	})
	history := HistoryFuncs{
		Load: func(_ context.Context, id string) ([]core.Message, error) {
			if id != "ticket" {
				return nil, core.ErrDenied
			}
			return slices.Clone(transcript), nil
		},
		Save: func(_ context.Context, id string, turn []core.Message) error {
			if id != "ticket" || len(turn) != 2 || turn[0].ID == "" || turn[1].ID == "" || turn[0].RunID != turn[1].RunID {
				return core.ErrInvalid
			}
			transcript = append(transcript, turn...)
			commits.Add(1)
			return nil
		},
	}
	open := func() (*Engine, *Session) {
		t.Helper()
		e, err := New(primary, WithStore(store), WithSessionSource(source), WithModels(ModelMap{"selected": selected}), WithHistory(history))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := e.Close(); err != nil {
				t.Error(err)
			}
		})
		s, err := e.Session(ctx, "ticket")
		if err != nil {
			t.Fatal(err)
		}
		if s.ID != "ticket" || s.Scope != "team" || s.Title != "Question" || s.ModelID != "selected" {
			t.Fatalf("session binding: %+v", s.SessionInfo)
		}
		return e, s
	}
	e, s := open()
	first, err := s.Chat(ctx, "one", Key("request-1"))
	if err != nil || first.Text != "answer one" {
		t.Fatalf("first turn: %+v %v", first, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if store.closed.Load() {
		t.Fatal("engine closed a caller-owned store")
	}
	without := mustOpen(t, Config{Store: store, Model: primary, SessionSource: source})
	if _, err := without.Session(ctx, "ticket"); !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("missing history: %v", err)
	}
	if err := without.Close(); err != nil {
		t.Fatal(err)
	}
	_, reopened := open()
	replay, err := reopened.Chat(ctx, "one", Key("request-1"))
	if err != nil || replay.RunID != first.RunID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	second, err := reopened.Chat(ctx, "two")
	if err != nil || second.Text != "answer two" {
		t.Fatalf("second turn: %+v %v", second, err)
	}
	if attaches.Load() != 1 || calls.Load() != 2 || commits.Load() != 2 || len(transcript) != 6 {
		t.Fatalf("attaches=%d calls=%d commits=%d messages=%d", attaches.Load(), calls.Load(), commits.Load(), len(transcript))
	}
	if err := store.View(ctx, func(r Reader) error {
		if _, err := r.Get("messages", "ticket"); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("external transcript copied: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHostRejectedBindingsLeaveNoSession(t *testing.T) {
	ctx := integrationContext(t)
	source := SessionSourceFunc(func(_ context.Context, id string) (SessionConfig, error) {
		switch id {
		case "mismatch":
			return SessionConfig{ID: "another"}, nil
		case "forbidden-model":
			return SessionConfig{ModelID: "restricted"}, nil
		case "unknown-model":
			return SessionConfig{ModelID: "unregistered"}, nil
		case "forbidden-tool":
			return SessionConfig{Toolset: toolset.Editor()}, nil
		case "child-tool":
			return SessionConfig{Delegates: []Delegate{{Name: "writer", When: "edit", Toolset: toolset.Editor()}}}, nil
		case "temporary":
			return SessionConfig{Temporary: true}, nil
		default:
			return SessionConfig{}, core.ErrDenied
		}
	})
	models := ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
		if id == "restricted" {
			return nil, core.ErrDenied
		}
		return nil, core.ErrNotFound
	})
	e := mustOpen(t, Config{ModelID: "mock/demo", SessionSource: source, Models: models, Store: NewMemoryStore(), Toolset: toolset.ReadOnly().With(toolset.Delegation)})
	for id, want := range map[string]error{
		" ": core.ErrInvalid, "mismatch": core.ErrConflict, "forbidden-session": core.ErrDenied, "forbidden-model": core.ErrDenied,
		"unknown-model": core.ErrNotFound, "forbidden-tool": core.ErrDenied, "child-tool": core.ErrDenied, "temporary": core.ErrUnsupported,
	} {
		if _, err := e.Session(ctx, id); !errors.Is(err, want) {
			t.Errorf("attach %q: got %v, want %v", id, err, want)
		}
	}
	if page, err := e.Sessions().List(ctx, "", Page{}); err != nil || len(page.Items) != 0 {
		t.Fatalf("rejected sessions: %+v, %v", page, err)
	}
}

func TestHostAdditionalRoleKeepsDefaultAndExplicitNone(t *testing.T) {
	ctx := integrationContext(t)
	var specialist, standard atomic.Int32
	reg := core.NewToolRegistry()
	def := core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "2"}, Description: "Look up a host record", Schema: json.RawMessage(`{"type":"object"}`)}
	if err := reg.Register(def, func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, core.ErrDenied }); err != nil {
		t.Fatal(err)
	}
	main := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if isChildRequest(r) {
			if len(r.Tools) != 1 || r.Tools[0].Ref != def.Ref || len(r.Messages) != 1 || r.Messages[0].Text != "locate" {
				return core.Reply{}, core.ErrDenied
			}
			standard.Add(1)
			return core.Reply{Text: "found source"}, nil
		}
		last := r.Messages[len(r.Messages)-1]
		if !strings.Contains(last.Text, "found source") || !strings.Contains(last.Text, "verified") {
			return core.Reply{}, core.ErrInvalid
		}
		return core.Reply{Text: "combined"}, nil
	})
	audit := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if !isChildRequest(r) || len(r.Tools) != 0 || len(r.Messages) != 1 || r.Messages[0].Text != "check" {
			return core.Reply{}, core.ErrDenied
		}
		specialist.Add(1)
		return core.Reply{Text: "verified"}, nil
	})
	source := SessionSourceFunc(func(context.Context, string) (SessionConfig, error) {
		return SessionConfig{Delegates: []Delegate{{Name: "audit", When: "verify", ModelID: "auditor", Toolset: toolset.None()}}}, nil
	})
	e, err := New(main, WithSessionSource(source), WithModels(ModelMap{"auditor": audit}), WithToolset(toolset.Of(toolset.Delegation)), WithTools(reg))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Session(ctx, "team")
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Chat(ctx, "private parent question", DelegateTo("default", "locate"), DelegateTo("audit", "check"))
	if err != nil || r.State != "Succeeded" || r.Text != "combined" || standard.Load() != 1 || specialist.Load() != 1 {
		t.Fatalf("roles: %+v %v", r, err)
	}
}

func TestHostSessionNoneCannotDelegateOrRunGuessedTools(t *testing.T) {
	ctx := integrationContext(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var dispatches atomic.Int32
	model := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if len(r.Tools) != 0 {
			return core.Reply{}, core.ErrDenied
		}
		close(started)
		select {
		case <-release:
			return core.Reply{Text: "done"}, nil
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		}
	})
	e := mustOpen(t, Config{Model: model, Toolset: toolset.ReadOnly().With(toolset.Delegation),
		Runner: core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
			dispatches.Add(1)
			return raw("secret"), nil
		})})
	s := mustCreate(t, e, SessionConfig{Toolset: toolset.None()})
	if _, err := s.Send(ctx, "request", DelegateTo("default", "read")); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("disabled plan: %v", err)
	}
	run, err := s.Send(ctx, "do nothing")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "read"}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("disabled spawn: %v", err)
	}
	unknown := core.ToolCall{Tool: core.ToolRef{Name: "unregistered", Version: "1"}}
	if _, err := e.Tools().Call(ctx, run.TaskID, unknown); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("unregistered tool: %v", err)
	}
	fileDef, _ := core.BuiltinTool("read_file")
	ref := fileDef.Ref
	if _, err := e.Tools().Load(ctx, run.TaskID, ref); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("disabled tool load: %v", err)
	}
	res, err := e.Tools().Call(ctx, run.TaskID, core.ToolCall{Tool: ref, Args: raw(map[string]string{"path": "private"})})
	if err != nil || res.State != "Denied" || dispatches.Load() != 0 {
		t.Fatalf("disabled tool ran: %+v %v", res, err)
	}
	close(release)
	if done, err := e.Runs().Wait(ctx, run.ID); err != nil || done.State != "Succeeded" {
		t.Fatalf("main task: %+v %v", done, err)
	}
}

func TestHostDefaultCannotOverrideModelOrUseUnboundProfile(t *testing.T) {
	ctx := integrationContext(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var unauthorized atomic.Int32
	model := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if isChildRequest(r) {
			unauthorized.Add(1)
			return core.Reply{}, core.ErrDenied
		}
		close(started)
		select {
		case <-release:
			return core.Reply{Text: "done"}, nil
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		}
	})
	other := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		unauthorized.Add(1)
		return core.Reply{Text: "wrong client"}, nil
	})
	e := mustOpen(t, Config{Model: model, Models: ModelMap{"other": other}, Toolset: toolset.Of(toolset.Delegation)})
	s := mustCreate(t, e, SessionConfig{})
	profile, err := e.Agents().SaveProfile(ctx, Profile{Name: "off-session", ModelID: "other"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Send(ctx, "hold")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "override default", ModelID: "other"}); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("default model override: %v", err)
	}
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "not attached", ProfileID: profile.ID}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("unbound profile: %v", err)
	}
	close(release)
	if done, err := e.Runs().Wait(ctx, run.ID); err != nil || done.State != "Succeeded" || unauthorized.Load() != 0 {
		t.Fatalf("unauthorized delegation: %+v calls=%d err=%v", done, unauthorized.Load(), err)
	}
}

func TestHostCancelWithdrawsOnlyItsPendingApproval(t *testing.T) {
	ctx := integrationContext(t)
	var dispatches atomic.Int32
	e := mustOpen(t, Config{Mode: core.WorkspaceWrite, Policy: core.AuthorizeFunc(askForWriteForTest), Toolset: toolset.Only("write_file"),
		Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			return core.Reply{Calls: []core.ProposedCall{callForTest("proposed", "write_file", `{"path":"note","content":"test"}`)}}, nil
		}),
		Runner: core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
			dispatches.Add(1)
			return raw("changed"), nil
		}),
	})
	ask := func() RunResult {
		t.Helper()
		s := mustCreate(t, e, SessionConfig{Scope: "shared"})
		result, err := s.Chat(ctx, "write")
		if err != nil || result.WaitReason != "approval" || result.ApprovalID == "" {
			t.Fatalf("missing approval: %+v %v", result, err)
		}
		return result
	}
	first, second := ask(), ask()
	for i, res := range []RunResult{first, second} {
		approval, err := e.Approvals().Get(ctx, res.ApprovalID)
		if err != nil {
			t.Fatal(err)
		}
		run, err := e.Runs().Status(ctx, res.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Runs().Cancel(ctx, res.RunID, "stop", Expect(run.Version)); err != nil {
			t.Fatal(err)
		}
		done, err := e.Runs().Wait(ctx, res.RunID)
		if err != nil || done.State != "Cancelled" || done.ApprovalID != "" || done.WaitReason != "" {
			t.Fatalf("terminal run: %+v %v", done, err)
		}
		pending, err := e.Approvals().Pending(ctx, "shared")
		if err != nil || len(pending) != 1-i || i == 0 && pending[0].ID != second.ApprovalID {
			t.Fatalf("unexpected pending set: %+v %v", pending, err)
		}
		call, err := e.Tools().Result(ctx, approval.CallID)
		if err != nil || call.State != "Cancelled" {
			t.Fatalf("stale call: %+v %v", call, err)
		}
		_, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: approval.ID, Choice: core.AllowOnce}, Expect(approval.Version))
		if !errors.Is(err, core.ErrConflict) || dispatches.Load() != 0 {
			t.Fatalf("late approval: %v, dispatched=%d", err, dispatches.Load())
		}
	}
}
