package workbench

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/core"
)

// Hold each model call at a known point so the tests can distinguish a
// pending stop from a confirmed cancellation and check which worker exited.
type subagentCall struct {
	ctx      context.Context
	messages []core.Message
	answer   chan string
	deltas   chan core.Delta
	barrier  chan (<-chan struct{})
}

type subagentModel chan subagentCall

func (m subagentModel) Generate(ctx context.Context, req core.Request) (core.Reply, error) {
	return m.Stream(ctx, req, nil)
}

func (m subagentModel) Stream(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
	call := subagentCall{ctx: ctx, messages: req.Messages, answer: make(chan string, 1), deltas: make(chan core.Delta), barrier: make(chan (<-chan struct{}))}
	select {
	case m <- call:
	case <-ctx.Done():
		return core.Reply{}, ctx.Err()
	}
	var reply core.Reply
	for {
		select {
		case release := <-call.barrier:
			<-release
		case text := <-call.answer:
			reply.Text = text
			return reply, nil
		case d := <-call.deltas:
			if d.Kind == "reasoning_summary" {
				if !req.IncludeReasoningSummary {
					continue
				}
				reply.ReasoningSummary += d.Text
				reply.ReasoningKind = d.ReasoningKind
			}
			if emit != nil {
				if err := emit(d); err != nil {
					return core.Reply{}, err
				}
			}
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		}
	}
}

func (c subagentCall) delta(t *testing.T, d core.Delta) {
	t.Helper()
	select {
	case c.deltas <- d:
	case <-c.ctx.Done():
		t.Fatal(c.ctx.Err())
	case <-time.After(5 * time.Second):
		t.Fatal("model did not accept preview")
	}
}

func subagentHost(t *testing.T, ctx context.Context) (*host, *app.Engine, string, func() subagentCall) {
	t.Helper()
	h := &host{mode: core.WorkspaceWrite, fallbackID: "offline", label: "Offline"}
	cfg := h.engineConfig()
	cfg.SessionPolicy = nil
	calls := make(subagentModel)
	cfg.Models = app.ModelMap{h.fallbackID: calls}
	w, e := policyManager(t, h, cfg)
	return h, e, w.ID, func() subagentCall {
		t.Helper()
		select {
		case c := <-calls:
			return c
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return subagentCall{}
		}
	}
}

func TestAgentControl(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	h, e, workspace, next := subagentHost(t, ctx)
	start := func() app.Run {
		t.Helper()
		s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: workspace})
		if err != nil {
			t.Fatal(err)
		}
		run, err := s.Send(ctx, "parent")
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	run := start()
	parent := next()
	other := start()
	next()
	spawn := func(goal string) (app.Child, subagentCall) {
		t.Helper()
		child, err := e.Agents().Spawn(ctx, run.TaskID, app.SpawnOptions{Task: goal, Isolation: "read_only"})
		if err != nil {
			t.Fatal(err)
		}
		return child, next()
	}
	first, a := spawn("research")
	second, b := spawn("review")
	manual, err := e.Tasks().Create(ctx, app.TaskSpec{ParentID: first.TaskID, Goal: "progress only"})
	if err != nil {
		t.Fatal(err)
	}
	base := request{WorkspaceID: workspace, SessionID: run.SessionID, RunID: run.ID}
	control := func(child app.Child, want string) request {
		t.Helper()
		q := base
		q.Op = "messages"
		out, err := h.call(ctx, q, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range out["activity"].([]object) {
			if row["taskID"] == manual.ID && row["agent"] != nil {
				t.Fatal("manual tasks cannot be controlled")
			}
			if row["taskID"] == child.TaskID && row["kind"] == "task" {
				info, ok := row["agent"].(object)
				if !ok || info["parentID"] != run.TaskID || row["state"] != want {
					t.Fatalf("expected %s, got %v", want, row)
				}
				q.Op, q.Key, q.TaskID, q.Version = "agentControl", newID(), child.TaskID, info["version"].(int64)
			}
		}
		if q.Version == 0 {
			t.Fatal("missing child task or version")
		}
		return q
	}
	act := func(q request, action, want string) {
		t.Helper()
		q.Action = action
		out, err := h.call(ctx, q, nil)
		if err != nil || out["state"] != want {
			t.Fatalf("%s: want %s, got %v, %v", action, want, out, err)
		}
	}
	q := control(first, "Running")
	q.Action = "stop"
	for i := range 8 {
		bad := q
		switch i {
		case 0:
			bad.TaskID = run.TaskID
		case 1:
			bad.TaskID = manual.ID
		case 2:
			bad.SessionID = other.SessionID
		case 3:
			bad.SessionID, bad.RunID = other.SessionID, other.ID
		case 4:
			bad.Version++
		case 5:
			bad.Key = ""
		case 6:
			bad.Text = "unexpected"
		case 7:
			bad.Action, bad.Text = "send", "   "
		}
		if _, err := h.call(ctx, bad, nil); err == nil {
			t.Fatalf("accepted invalid control %d", i)
		}
		if i < 4 {
			bad.Op = "agentDetail"
			if detail, err := h.call(ctx, bad, nil); err == nil || detail != nil {
				t.Fatalf("leaked unbound agent detail %d", i)
			}
		}
	}
	q.Text = "check again"
	act(q, "send", "Accepted")
	act(q, "send", "Accepted")
	a.answer <- "draft"
	updated := next()
	if len(updated.messages) != 2 || updated.messages[1].Text != q.Text {
		t.Fatal("expected one follow-up instruction", updated.messages)
	}
	follow := control(first, "Running")
	follow.Text = "check the last file"
	act(follow, "send", "Accepted")

	// A slow provider may take longer to exit than the host waits.
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	select {
	case b.barrier <- gate:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stop := control(second, "Running")
	before, err := e.Runs().Status(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	act(stop, "stop", "CancelRequested")
	// Both windows must see the stop before the model exits. Neither
	// subscription may receive child content or an internal instance ID.
	for _, op := range []string{"watch", "watchAgent"} {
		watch := base
		watch.Op, watch.After = op, before.Cursor
		if op == "watchAgent" {
			watch.TaskID = second.TaskID
		}
		seen := errors.New("stop observed")
		_, err = h.call(ctx, watch, func(ev object) error {
			if ev["kind"] != "agent.interrupt" {
				return nil
			}
			if ev["taskID"] != second.TaskID || ev["data"] != nil || ev["instanceID"] != nil || ev["persistent"] != true || ev["seq"].(int64) <= watch.After {
				t.Fatal("invalid stop notification", op, ev)
			}
			return seen
		})
		if !errors.Is(err, seen) {
			t.Fatal("missing stop notification", op, err)
		}
	}
	pending := control(second, "CancelRequested")
	pending.Action, pending.Text = "send", "too early"
	if _, err := h.call(ctx, pending, nil); err == nil {
		t.Fatal("sent another message before the worker stopped")
	}
	if !errors.Is(b.ctx.Err(), context.Canceled) || updated.ctx.Err() != nil || parent.ctx.Err() != nil {
		t.Fatal("stop affected the wrong worker")
	}
	release()
	if result, err := e.Agents().WaitAll(ctx, []string{second.ID}); err != nil || len(result) != 1 || result[0].State != "Cancelled" {
		t.Fatal("worker failed to confirm stop", result, err)
	}
	control(second, "Cancelled")
	updated.answer <- "earlier draft"
	latest := next()
	if last := latest.messages[len(latest.messages)-1]; last.Text != follow.Text {
		t.Fatalf("sibling cancellation lost queued input: %+v", latest.messages)
	}
	latest.answer <- "verified"
	if _, err := e.Agents().WaitAll(ctx, []string{first.ID}); err != nil {
		t.Fatal(err)
	}
	done := control(first, "Succeeded")
	done.Op = "agentDetail"
	detail, err := h.call(ctx, done, nil)
	if err != nil || detail["goal"] != "research" || detail["report"].(object)["conclusion"] != "verified" {
		t.Fatal(detail, err)
	}
	parent.answer <- "draft"
	summary := next()
	if !strings.Contains(summary.messages[len(summary.messages)-1].Text, "verified") {
		t.Fatal("viewing the report consumed the parent's result")
	}
	summary.answer <- "done"
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.Text != "done" {
		t.Fatal(result, err)
	}
}

func TestAgentControlReviewRequired(t *testing.T) {
	if status, message := reason(core.ErrReviewRequired); status != 409 || !strings.Contains(message, "重新委派") {
		t.Fatal(status, message)
	}
}

func TestAgentControlStoppedFollowup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	h, e, workspace, next := subagentHost(t, ctx)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: workspace})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Send(ctx, "parent")
	if err != nil {
		t.Fatal(err)
	}
	parent := next()
	child, err := e.Agents().Spawn(ctx, run.TaskID, app.SpawnOptions{Task: "inspect the issue", Isolation: "read_only"})
	if err != nil {
		t.Fatal(err)
	}
	original := next()
	q := request{Op: "agentControl", WorkspaceID: workspace, SessionID: run.SessionID, RunID: run.ID, TaskID: child.TaskID, Action: "stop", Version: 1, Key: newID()}
	if out, err := h.call(ctx, q, nil); err != nil || out["state"] != "Cancelled" || !errors.Is(original.ctx.Err(), context.Canceled) {
		t.Fatal(out, err)
	}
	parent.answer <- "draft"
	summary := next()
	summary.answer <- "done"
	if _, err = e.Runs().Wait(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	messages := request{Op: "messages", WorkspaceID: workspace, SessionID: run.SessionID}
	page, err := h.call(ctx, messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	var info object
	for _, row := range page["activity"].([]object) {
		if row["taskID"] == q.TaskID && row["kind"] == "task" {
			info = row["agent"].(object)
		}
	}
	if info == nil || info["canContinue"] != true || info["sessionVersion"] != page["sessionVersion"] {
		t.Fatal(info, page)
	}
	stop := q
	q.Key, q.Action, q.Text, q.Version = newID(), "send", "private user instruction", info["version"].(int64)
	if _, err = h.call(ctx, q, nil); err == nil {
		t.Fatal("started a follow-up without session guard")
	}
	q.SessionVersion = info["sessionVersion"].(int64)
	wrong := q
	wrong.SessionVersion++
	if _, err = h.call(ctx, wrong, nil); !errors.Is(err, core.ErrConflict) {
		t.Fatal("stale session accepted", err)
	}
	out, err := h.call(ctx, q, nil)
	if err != nil || out["state"] != "Accepted" || out["runID"] == run.ID || out["taskID"] == q.TaskID {
		t.Fatal(out, err)
	}
	rerun := next()
	if old, err := h.call(ctx, stop, nil); err != nil || old["state"] != "Cancelled" || rerun.ctx.Err() != nil {
		t.Fatal("replaying an earlier stop affected the follow-up", old, err, rerun.ctx.Err())
	}
	if m := rerun.messages; m[len(m)-1].Text != q.Text || !strings.Contains(m[0].Text, "inspect the issue") {
		t.Fatal(m)
	}
	if replay, err := h.call(ctx, q, nil); err != nil || replay["taskID"] != out["taskID"] || replay["runID"] != out["runID"] {
		t.Fatal("replayed followup", replay, err)
	}
	page, err = h.call(ctx, messages, nil)
	if err != nil || page["runID"] != out["runID"] || page["childConversation"] != true || page["state"] != "Running" {
		t.Fatal(page, err)
	}
	var found bool
	for _, row := range page["activity"].([]object) {
		if row["taskID"] == q.TaskID && row["kind"] == "task" && row["agent"].(object)["canContinue"] != false {
			t.Fatal("old stop still accepts another send", row)
		}
		if row["taskID"] == out["taskID"] && row["kind"] == "task" && row["state"] == "Running" {
			found = true
		}
	}
	if !found {
		t.Fatal("missing private worker on latest page", page)
	}
	detail := request{Op: "agentDetail", WorkspaceID: workspace, SessionID: run.SessionID, RunID: out["runID"].(string), TaskID: out["taskID"].(string)}
	if lines, err := h.call(ctx, detail, nil); err != nil || lines["goal"] != "inspect the issue" {
		t.Fatal(lines, err)
	}
	rerun.answer <- "resolved privately"
	if done, err := e.Runs().Wait(ctx, detail.RunID); err != nil || done.State != "Succeeded" || done.Text != "" {
		t.Fatal(done, err)
	}
}

func TestAgentControlBotOwnership(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	h, e, workspace, next := subagentHost(t, ctx)
	var err error
	h.bot, err = bot.Open(ctx, bot.Config{DataDir: t.TempDir(), Targets: h.targets, Engine: h.engine})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.bot.Close() })
	reply, err := h.bot.Send(ctx, bot.Request{Key: "dispatch", Text: "check", WorkspaceID: workspace, Mode: core.WorkspaceWrite})
	if err != nil || len(reply.Items) != 1 {
		t.Fatal(reply, err)
	}
	item := reply.Items[0]
	parent := next()
	child, err := e.Agents().Spawn(ctx, item.TaskID, app.SpawnOptions{Task: "check", Isolation: "read_only"})
	if err != nil {
		t.Fatal(err)
	}
	blocked := next()
	q := request{Op: "agentDetail", WorkspaceID: workspace, SessionID: item.SessionID, RunID: item.RunID, TaskID: child.TaskID}
	if out, err := h.call(ctx, q, nil); err != nil || out["goal"] != "check" || out["report"] != nil {
		t.Fatal(out, err)
	}
	q.Op, q.Action, q.Key, q.Version = "agentControl", "stop", "stop", 1
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatal("controlled a Bot-owned child", err)
	}
	if _, err := h.call(ctx, request{Op: "control", Action: "takeover", ItemID: item.ID, Version: item.Version, Key: "take"}, nil); err != nil {
		t.Fatal(err)
	}
	if out, err := h.call(ctx, q, nil); err != nil || out["state"] != "Cancelled" || blocked.ctx.Err() == nil || parent.ctx.Err() != nil {
		t.Fatal(out, err)
	}
	h.mode = core.ReadOnly
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatal("replayed a request after losing access", err)
	}
	for _, op := range []string{"messages", "watch", "agentDetail"} {
		q.Op = op
		if _, err := h.call(ctx, q, func(object) error { return errors.New("unexpected event") }); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("%s exposed restricted agent activity: %v", op, err)
		}
	}
}
