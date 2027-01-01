package app

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type runEffortModel struct{ core.ModelFunc }

func (runEffortModel) SupportsReasoningEffort(s string) bool { return s == "low" || s == "high" }

func runModelTools(t *testing.T, count *atomic.Int32) *core.ToolRegistry {
	t.Helper()
	reg := core.NewToolRegistry()
	if err := reg.Register(echoToolForTest(), func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
		count.Add(1)
		return args, nil
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func runModelProposal() core.Reply {
	return core.Reply{Calls: []core.ProposedCall{callForTest("once", "echo", `{"text":"saved progress"}`)}}
}

func TestRunModelSwitchRunning(t *testing.T) {
	ctx := integrationContext(t)
	a, b := make(agentTestModel), make(agentTestModel)
	var effects atomic.Int32
	cfg := Config{DataDir: t.TempDir(), ModelID: "A", Model: core.ModelFunc(a.generate),
		Models: ModelMap{"B": runEffortModel{b.generate}, "review": answerModel("review")},
		Tools:  runModelTools(t, &effects), Toolset: toolset.Of(toolset.Delegation), Mode: core.WorkspaceWrite}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "local", Title: "keep", ReferenceMode: "project",
		Delegates: []Delegate{{Name: "specialist", ModelID: "A", When: "Check.", Mode: core.ReadOnly, Toolset: toolset.None()}}})
	if _, err := s.SetApprovalModel(ctx, "review", Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	r, err := s.Send(ctx, "request")
	if err != nil {
		t.Fatal(err)
	}
	first := a.next(t, ctx, false)
	old, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil {
		t.Fatal(err)
	}
	change := RunModelOptions{RunID: r.ID, ModelID: "B", ReasoningEffort: "high", Tools: true}
	rec, err := s.SetRunModel(ctx, change, Expect(old.Version), Key("change"))
	if err != nil || rec.SessionVersion != old.Version+1 || rec.RunVersion != r.Version+1 || rec.RunID != r.ID || s.Version != rec.SessionVersion {
		t.Fatal(rec, err)
	}
	if replay, err := s.SetRunModel(ctx, change, Expect(old.Version), Key("change")); err != nil || replay != rec {
		t.Fatal("duplicate switch", replay, err)
	}
	now, err := read[sessionRow](ctx, e, "sessions", s.ID)
	old.ModelID, old.ReasoningEffort, old.Version, old.UpdatedAt = "B", "high", rec.SessionVersion, now.UpdatedAt
	if err != nil || !reflect.DeepEqual(old, now) {
		t.Fatal("session authority or reviewer changed", now, err)
	}
	if first.ctx.Err() != nil {
		t.Fatal("ordinary switch cancelled the running request")
	}
	first.answer <- runModelProposal()
	next := b.next(t, ctx, false)
	m := next.req.Messages
	if next.req.ReasoningEffort != "high" || len(m) != 3 || m[0].Text != "request" || m[2].Parts[0].CallID != "once" ||
		!strings.Contains(m[2].Text, "saved progress") || effects.Load() != 1 || !reflect.DeepEqual(first.req.Tools, next.req.Tools) {
		t.Fatal("lost progress or tools", next.req, effects.Load())
	}
	next.answer <- core.Reply{Text: "from B"}
	if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Succeeded" || result.Text != "from B" || result.Usage.Calls != 2 {
		t.Fatal(result, err)
	}
	checkRunModelUsage(t, e, r.ID, "ok")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil || s.ModelID != "B" || s.ReasoningEffort != "high" || s.Version != rec.SessionVersion || s.ApprovalModelID != "review" {
		t.Fatal(s, err)
	}
	r, err = s.Send(ctx, "next")
	if err != nil {
		t.Fatal(err)
	}
	again := b.next(t, ctx, false)
	if m := again.req.Messages; len(m) != 3 || m[0].Text != "request" || m[1].Text != "from B" || m[2].Text != "next" || again.req.ReasoningEffort != "high" {
		t.Fatal(again.req)
	}
	again.answer <- core.Reply{Text: "still B"}
	if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.Text != "still B" || effects.Load() != 1 {
		t.Fatal(result, effects.Load(), err)
	}
}

func checkRunModelUsage(t *testing.T, e *Engine, id, outcome string) {
	t.Helper()
	page, err := e.UsageRecords(t.Context(), id, Page{})
	if err != nil || len(page.Items) != 2 {
		t.Fatal(page, err)
	}
	byModel := map[string]UsageRecord{}
	for _, u := range page.Items {
		byModel[u.Model] = u
	}
	if byModel["A"].Outcome != outcome || byModel["A"].ModelSwitchReason != "" || byModel["B"].Outcome != "ok" || byModel["B"].ModelSwitchReason != "session.options" {
		t.Fatal("wrong dispatch attribution", page.Items)
	}
}

func TestRunModelSwitchAndAppendKeepExecutedTool(t *testing.T) {
	ctx := integrationContext(t)
	a, b := make(agentTestModel), make(agentTestModel)
	var effects atomic.Int32
	e := mustOpen(t, Config{ModelID: "A", Model: core.ModelFunc(a.generate), Models: ModelMap{"B": core.ModelFunc(b.generate)}, Tools: runModelTools(t, &effects)})
	s := mustCreate(t, e, SessionConfig{Scope: "local"})
	r, err := s.Send(ctx, "continue")
	if err != nil {
		t.Fatal(err)
	}
	a.next(t, ctx, false).answer <- runModelProposal()
	interrupted := a.next(t, ctx, false)
	if effects.Load() != 1 || len(interrupted.req.Messages) != 3 {
		t.Fatal("missing original receipt", interrupted.req)
	}
	rec, err := s.SetRunModel(ctx, RunModelOptions{RunID: r.ID, ModelID: "B", Tools: true}, Expect(s.Version))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Append(ctx, r.ID, "verify", Expect(rec.RunVersion)); err != nil {
		t.Fatal(err)
	}
	next := b.next(t, ctx, false)
	if len(next.req.Messages) != 4 || next.req.Messages[3].Text != "verify" || !reflect.DeepEqual(next.req.Messages[:3], interrupted.req.Messages) || effects.Load() != 1 {
		t.Fatal("receipt lost or tool replayed", next.req.Messages, effects.Load())
	}
	next.answer <- core.Reply{Text: "ok"}
	if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Succeeded" || effects.Load() != 1 {
		t.Fatal(result, err)
	}
}

func TestRunModelLateFailureChargedToOriginalModel(t *testing.T) {
	ctx := integrationContext(t)
	started, release := make(chan struct{}), make(chan struct{})
	e := mustOpen(t, Config{ModelID: "A", Models: ModelMap{"B": answerModel("B")}, Model: core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		close(started)
		select {
		case <-release:
			return core.Reply{Usage: costUsage(100, 1, 3)}, errors.New("old model failed")
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		}
	})})
	s := mustCreate(t, e, SessionConfig{Scope: "local"})
	r, err := s.Send(ctx, "continue")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := s.SetRunModel(ctx, RunModelOptions{RunID: r.ID, ModelID: "B"}, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Succeeded" || result.Text != "B" || result.Usage.Calls != 2 || number(result.Usage.CostMicroUSD) != 3 {
		t.Fatal(result, err)
	}
	checkRunModelUsage(t, e, r.ID, "failed")
}

func TestRunModelEffortBeforeDispatch(t *testing.T) {
	ctx := integrationContext(t)
	started, release := make(chan struct{}), make(chan struct{})
	var resolutions atomic.Int32
	calls := make(agentTestModel)
	e := mustOpen(t, Config{ModelID: "A", Models: ModelResolverFunc(func(ctx context.Context, id string) (core.LanguageModel, error) {
		// Session creation resolves A first. Stop the worker between its read
		// of the old effort and the actual dispatch transaction.
		if resolutions.Add(1) == 2 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return runEffortModel{calls.generate}, nil
	})})
	s := mustCreate(t, e, SessionConfig{Scope: "local", ReasoningEffort: "low"})
	r, err := s.Send(ctx, "compute")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := s.SetRunModel(ctx, RunModelOptions{RunID: r.ID, ModelID: "A", ReasoningEffort: "high"}, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	close(release)
	call := calls.next(t, ctx, false)
	if call.req.ReasoningEffort != "high" {
		t.Fatal("stale effort was admitted", call.req)
	}
	call.answer <- core.Reply{Text: "ok"}
	if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Succeeded" || result.Usage.Calls != 1 {
		t.Fatal(result, err)
	}
}

// Sample every row the change is allowed to write, including events and the
// frame. A rejected change must leave the whole binding and approval intact.
func runModelSnapshot(t *testing.T, e *Engine, r Run) string {
	t.Helper()
	var snapshot []string
	err := e.store.View(t.Context(), func(reader Reader) error {
		for _, bucket := range []string{"sessions", "runs", "tasks", "frames", "events:" + r.ID, "approvals", "tool_calls"} {
			rows, err := reader.List(bucket)
			if err != nil {
				return err
			}
			snapshot = append(snapshot, digest(raw(rows)))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(snapshot, "/")
}

func TestRunModelRejectedChangesAreAtomic(t *testing.T) {
	ctx := integrationContext(t)
	a := make(agentTestModel)
	var effects atomic.Int32
	e := mustOpen(t, Config{Model: core.ModelFunc(a.generate), Models: ModelMap{"B": answerModel("bad")}, Tools: runModelTools(t, &effects)})
	s := mustCreate(t, e, SessionConfig{Scope: "local"})
	r, err := s.Send(ctx, "do it")
	if err != nil {
		t.Fatal(err)
	}
	first := a.next(t, ctx, false)
	other := mustCreate(t, e, SessionConfig{Scope: s.Scope})
	foreign, err := other.Send(ctx, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	second := a.next(t, ctx, false)
	before := runModelSnapshot(t, e, r)
	base := RunModelOptions{RunID: r.ID, ModelID: "B", Tools: true}
	reject := func(ctx context.Context, in RunModelOptions, want error, opts ...Option) {
		t.Helper()
		if _, err := s.SetRunModel(ctx, in, opts...); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
		if runModelSnapshot(t, e, r) != before || s.ModelID != "host" || s.Version != 2 {
			t.Fatal("rejected switch mutated state")
		}
	}
	reject(ctx, base, core.ErrVersionRequired)
	reject(ctx, base, core.ErrConflict, Expect(r.Version))
	reject(context.WithValue(ctx, childIdentity{}, "child"), base, core.ErrDenied, Expect(s.Version))
	bad := base
	bad.RunID = foreign.ID
	reject(ctx, bad, core.ErrConflict, Expect(s.Version))
	bad = base
	bad.ModelID = "unavailable"
	reject(ctx, bad, core.ErrNotFound, Expect(s.Version))
	bad = base
	bad.Tools = false
	reject(ctx, bad, ErrModelTools, Expect(s.Version))
	bad = base
	bad.ReasoningEffort = "high"
	reject(ctx, bad, ErrModelEffort, Expect(s.Version))
	first.answer <- core.Reply{Text: "A"}
	second.answer <- core.Reply{Text: "other"}
	for _, id := range []string{r.ID, foreign.ID} {
		if result, err := e.Runs().Wait(ctx, id); err != nil || result.State != "Succeeded" {
			t.Fatal(result, err)
		}
	}
	if _, err = s.SetRunModel(ctx, base, Expect(s.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("retired run changed idle session", err)
	}
	newRun, err := s.Send(ctx, "later")
	if err != nil {
		t.Fatal(err)
	}
	third := a.next(t, ctx, false)
	if _, err = s.SetRunModel(ctx, base, Expect(s.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("old request followed the new run", err)
	}
	third.answer <- core.Reply{Text: "still A"}
	if result, err := e.Runs().Wait(ctx, newRun.ID); err != nil || result.Text != "still A" {
		t.Fatal(result, err)
	}
}

func TestRunModelImageAndBotGuards(t *testing.T) {
	ctx := integrationContext(t)
	a := make(agentTestModel)
	e := mustOpen(t, Config{Model: sessionVisionModel{a.generate}, Models: ModelMap{"B": answerModel("text only")}})
	s := mustCreate(t, e, SessionConfig{Scope: "local"})
	r, err := s.SendPartsWithUploads(ctx, "", []core.Part{{Kind: "image"}}, []ImageUpload{{Index: 0, Name: "a.png", Data: sessionPNG(t, 1)}})
	if err != nil {
		t.Fatal(err)
	}
	first := a.next(t, ctx, false)
	before := runModelSnapshot(t, e, r)
	if _, err = s.SetRunModel(ctx, RunModelOptions{RunID: r.ID, ModelID: "B"}, Expect(s.Version)); !errors.Is(err, ErrModelVision) || runModelSnapshot(t, e, r) != before {
		t.Fatal("changed model with an image in context", err)
	}
	first.answer <- core.Reply{Text: "seen"}
	if res, err := e.Runs().Wait(ctx, r.ID); err != nil || res.Text != "seen" {
		t.Fatal(res, err)
	}
	bot := botDispatch("locked", "read", core.ReadOnly)
	bot.Scope = bot.WorkspaceID
	r, err = e.StartBotSession(ctx, bot)
	if err != nil {
		t.Fatal(err)
	}
	call := a.next(t, ctx, false)
	s, err = e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	before = runModelSnapshot(t, e, r)
	if _, err = s.SetRunModel(ctx, RunModelOptions{RunID: r.ID, ModelID: "B"}, Expect(s.Version)); !errors.Is(err, core.ErrDenied) || runModelSnapshot(t, e, r) != before {
		t.Fatal("changed a workspace-scoped Bot", err)
	}
	call.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, r.ID); err != nil || res.Text != "done" {
		t.Fatal(res, err)
	}
}

func TestRunModelSignedContinuation(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "already accepted"
		if late {
			name = "issued after switch"
		}
		t.Run(name, func(t *testing.T) {
			ctx := integrationContext(t)
			a, b := make(agentTestModel), make(agentTestModel)
			var effects atomic.Int32
			e := mustOpen(t, Config{ModelID: "A", Model: turnProtocolModel{a.generate}, Models: ModelMap{"B": core.ModelFunc(b.generate)},
				Tools: runModelTools(t, &effects), Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
					return core.Decision{Verdict: "ask"}, nil
				})})
			s := mustCreate(t, e, SessionConfig{Scope: "local"})
			r, err := s.Send(ctx, "check")
			if err != nil {
				t.Fatal(err)
			}
			first := a.next(t, ctx, false)
			change := RunModelOptions{RunID: r.ID, ModelID: "B", Tools: true}
			if late {
				if _, err = s.SetRunModel(ctx, change, Expect(s.Version)); err != nil {
					t.Fatal(err)
				}
			}
			first.answer <- runModelProposal().WithResponseReasoning(first.req, "turn-model", []core.ResponseReasoning{{ID: "id", EncryptedContent: "private"}})
			if late {
				next := b.next(t, ctx, false)
				if len(next.req.Messages) != 1 || next.req.Messages[0].Text != "check" || len(next.req.ResponseReasoning("turn-model", 1)) != 0 || effects.Load() != 0 {
					t.Fatal("forwarded an unaccepted private proposal", next.req)
				}
				next.answer <- core.Reply{Text: "ok"}
			} else {
				waiting, err := e.waitRun(ctx, r.ID, true)
				if err != nil || waiting.ApprovalID == "" {
					t.Fatal(waiting, err)
				}
				before := runModelSnapshot(t, e, r)
				if _, err = s.SetRunModel(ctx, change, Expect(s.Version)); !errors.Is(err, ErrModelContinuation) || runModelSnapshot(t, e, r) != before {
					t.Fatal("changed an accepted private continuation", err)
				}
				if _, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: waiting.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
					t.Fatal(err)
				}
				next := a.next(t, ctx, false)
				if len(next.req.ResponseReasoning("turn-model", 1)) != 1 || effects.Load() != 1 {
					t.Fatal("lost original continuation or receipt", next.req)
				}
				next.answer <- core.Reply{Text: "ok"}
			}
			if result, err := e.Runs().Wait(ctx, r.ID); err != nil || result.State != "Succeeded" || result.Text != "ok" {
				t.Fatal(result, err)
			}
		})
	}
}

func TestRunModelStopThenSend(t *testing.T) {
	ctx := integrationContext(t)
	a, b := make(agentTestModel), make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), ModelID: "A", Model: core.ModelFunc(a.generate), Models: ModelMap{"B": runEffortModel{b.generate}}}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "local"})
	r, err := s.Send(ctx, "continue this")
	if err != nil {
		t.Fatal(err)
	}
	first := a.next(t, ctx, false)
	rec, err := s.SetRunModel(ctx, RunModelOptions{RunID: r.ID, ModelID: "B", ReasoningEffort: "low"}, Expect(s.Version))
	if err != nil || rec.RunVersion != r.Version+1 {
		t.Fatal(rec, err)
	}
	if _, err = e.Runs().Cancel(ctx, r.ID, "stale", Expect(r.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("old run version accepted", err)
	}
	if _, err = e.Runs().Cancel(ctx, r.ID, "stop", Expect(rec.RunVersion)); err != nil {
		t.Fatal(err)
	}
	if done, err := e.Runs().Wait(ctx, r.ID); err != nil || done.State != "Cancelled" || first.ctx.Err() == nil {
		t.Fatal(done, err)
	}
	if _, err = s.SetRunModel(ctx, RunModelOptions{RunID: r.ID, ModelID: "A"}, Expect(s.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("changed a stopped run", err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.Send(ctx, "additional input")
	if err != nil || next.ID == r.ID || next.TaskID == r.TaskID {
		t.Fatal(next, err)
	}
	active := b.next(t, ctx, false)
	m := active.req.Messages
	if active.req.ReasoningEffort != "low" || len(m) != 3 || m[0].Text != "continue this" || !strings.Contains(m[1].Text, "User stopped") || m[2].Text != "additional input" {
		t.Fatal("missing progress or stale model", active.req)
	}
	active.answer <- core.Reply{Text: "new answer"}
	if done, err := e.Runs().Wait(ctx, next.ID); err != nil || done.State != "Succeeded" || done.Text != "new answer" {
		t.Fatal(done, err)
	}
	for id, model := range map[string]string{r.ID: "A", next.ID: "B"} {
		page, err := e.UsageRecords(ctx, id, Page{})
		if err != nil || len(page.Items) != 1 || page.Items[0].Model != model {
			t.Fatal("wrong model attribution", id, page, err)
		}
	}
}
