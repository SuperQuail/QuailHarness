package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

func integrationContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func mustOpen(t *testing.T, c Config) *Engine {
	t.Helper()
	e, err := Open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	return e
}

func mustCreate(t *testing.T, e *Engine, c SessionConfig) *Session {
	t.Helper()
	s, err := e.Sessions().Create(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func callForTest(id, name, args string) core.ProposedCall {
	return core.ProposedCall{CallID: id, Tool: core.ToolRef{Name: name}, Args: json.RawMessage(args)}
}

func isChildRequest(r core.Request) bool {
	for _, b := range r.Instructions {
		if b.ID == "core.child" {
			return true
		}
	}
	return false
}

func TestExternalHostWithoutCoreConfig(t *testing.T) {
	ctx := integrationContext(t)
	prev := []core.Message{{Seq: 41, Role: "user", Text: "previous"}, {Seq: 42, Role: "assistant", Text: "one"}}
	var calls atomic.Int64
	history := HistoryFuncs{
		Load: func(_ context.Context, id string) ([]core.Message, error) {
			if id != "host-session" {
				return nil, core.ErrInvalid
			}
			return slices.Clone(prev), nil
		},
		Save: func(_ context.Context, id string, xs []core.Message) error {
			if len(xs) != 2 || xs[0].ID == "" || xs[1].RunID == "" {
				return core.ErrInvalid
			}
			prev = append(prev, xs...)
			return nil
		},
	}
	model := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if len(r.Messages) != len(prev)+1 || r.Messages[0].Text != "previous" || !slices.ContainsFunc(r.Instructions, func(b prompt.Block) bool { return b.Content == "host-rules" }) {
			return core.Reply{}, fmt.Errorf("missing history/instructions: %+v", r)
		}
		calls.Add(1)
		return core.Reply{Text: "answer " + r.Messages[len(r.Messages)-1].Text}, nil
	})
	e, err := New(model, WithHistory(history), WithInstructions(InstructionFunc(func(ctx context.Context, i InstructionInput) ([]prompt.Block, error) {
		return []prompt.Block{{ID: "app", Content: "host-rules"}}, nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Session(ctx, "host-session")
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Chat(ctx, "question", Key("same"))
	if err != nil || r.State != "Succeeded" || r.Text != "answer question" {
		t.Fatal(r, err)
	}
	retry, err := s.Chat(ctx, "question", Key("same"))
	if err != nil || retry.RunID != r.RunID || calls.Load() != 1 {
		t.Fatal(retry, err)
	}
	_, err = s.Send(ctx, "different", Key("same"))
	if !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	s2, err := e.Session(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	r, err = s2.Chat(ctx, "two")
	if err != nil || r.State != "Succeeded" || len(prev) != 6 || calls.Load() != 2 {
		t.Fatal(r, err, len(prev))
	}
	for i, msg := range prev {
		if msg.Seq != int64(41+i) {
			t.Fatalf("host sequence at %d: got %d", i, msg.Seq)
		}
	}
	if _, err := read[[]core.Message](ctx, e, "messages", s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("duplicated external history: %v", err)
	}
	if _, err := s.Send(ctx, "stale"); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
}

func TestParallelQuestionDoesNotGrantApproval(t *testing.T) {
	ctx := integrationContext(t)
	var executions atomic.Int32
	reg := core.NewToolRegistry()
	err := reg.Register(core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Read a record", Schema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, json.RawMessage) (json.RawMessage, error) {
			executions.Add(1)
			return raw("record"), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	authorize := core.AuthorizeFunc(func(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name == "lookup" {
			return core.Decision{Verdict: "ask"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if !isChildRequest(req) {
			if !strings.Contains(last.Text, "answered") || !strings.Contains(last.Text, "read record") {
				return core.Reply{}, core.ErrInvalid
			}
			return core.Reply{Text: "done"}, nil
		}
		if last.Role == "tool" {
			switch last.Text {
			case `{"answer":"yes"}`:
				return core.Reply{Text: "answered"}, nil
			case `"record"`:
				return core.Reply{Text: "read record"}, nil
			default:
				return core.Reply{}, core.ErrInvalid
			}
		}
		if last.Text == "question" {
			return core.Reply{Calls: []core.ProposedCall{callForTest("q", "ask_user", `{"question":"Show details?"}`)}}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{callForTest("read", "lookup", "{}")}}, nil
	})
	cfg := Config{Model: model, Policy: authorize, Tools: reg, Toolset: toolset.Of(toolset.Delegation, toolset.Questions), DataDir: t.TempDir()}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	run, err := s.Send(ctx, "review", DelegateTo("default", "question"), DelegateTo("default", "read"))
	if err != nil {
		t.Fatal(err)
	}
	sub, err := e.Events().Subscribe(ctx, run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	var question, approval bool
	for !question || !approval {
		ev, err := sub.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		question = question || ev.Kind == "input.requested"
		approval = approval || ev.Kind == "tool.pending" && ev.ApprovalID != ""
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	status, err := e.Runs().Status(ctx, run.ID)
	if err != nil || status.WaitReason != "input" || status.ApprovalID == "" {
		t.Fatal(status, err)
	}
	if _, err = e.Runs().Append(ctx, run.ID, "yes", Expect(status.Version)); err != nil {
		t.Fatal(err)
	}
	next, err := e.Runs().Status(ctx, run.ID)
	if err != nil || next.WaitReason != "approval" || next.ApprovalID != status.ApprovalID || executions.Load() != 0 {
		t.Fatal(next, err, executions.Load())
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: next.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	done, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || done.State != "Succeeded" || executions.Load() != 1 {
		t.Fatal(done, err, executions.Load())
	}
}

func TestDelegationAlwaysChecksResolvedRole(t *testing.T) {
	ctx := integrationContext(t)
	var childCalls, checks atomic.Int32
	model := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if isChildRequest(r) {
			childCalls.Add(1)
			return core.Reply{Text: "unexpected child"}, nil
		}
		last := r.Messages[len(r.Messages)-1]
		if last.Role == "tool" {
			if len(last.Parts) != 1 || !last.Parts[0].Failed || strings.Contains(last.Text, "sensitive") {
				return core.Reply{}, core.ErrInvalid
			}
			return core.Reply{Text: "refused"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{callForTest("omit", "agent_spawn", `{"task":"check"}`)}}, nil
	})
	authorize := core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		var args struct{ Role string }
		if tc.Call.Tool.Name == "agent_spawn" && decode(tc.Call.Args, &args) == nil && args.Role == "default" {
			checks.Add(1)
			return core.Decision{Verdict: "deny", Reason: "sensitive host policy"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	e := mustOpen(t, Config{Model: model, Policy: authorize, Toolset: toolset.Of(toolset.Delegation)})
	chat := mustCreate(t, e, SessionConfig{})
	r, err := chat.Chat(ctx, "delegate")
	if err != nil || r.State != "Succeeded" || r.Text != "refused" {
		t.Fatal(r, err)
	}
	r, err = chat.Chat(ctx, "specified", DelegateTo("default", "check"))
	if err != nil || r.State != "Failed" || childCalls.Load() != 0 || checks.Load() != 2 {
		t.Fatal(r, err, checks.Load(), childCalls.Load())
	}
}

func TestEngineValidatesBeforeToolSideEffects(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	reg := core.NewToolRegistry()
	def := core.ToolDef{Ref: core.ToolRef{Name: "push", Version: "1"}, Description: "push data", Schema: raw(map[string]any{"type": "object", "required": []string{"value"}})}
	if err := reg.Register(def, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		return nil, errors.New("sensitive backend information")
	}); err != nil {
		t.Fatal(err)
	}
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		last := r.Messages[len(r.Messages)-1]
		if last.Role == "tool" {
			if strings.Contains(last.Text, "sensitive") || !last.Parts[0].Failed {
				return core.Reply{}, core.ErrInvalid
			}
			if last.Parts[0].CallID == "bad" {
				first := r.Messages[len(r.Messages)-2]
				if !strings.Contains(last.Text, "invalid_arguments") || !strings.Contains(last.Text, "value") ||
					first.Role != "tool" || first.Parts[0].CallID != "ok" || !first.Parts[0].Failed || !strings.Contains(first.Text, "batch_skipped") {
					return core.Reply{}, fmt.Errorf("incomplete batch feedback: %v", r.Messages)
				}
				return core.Reply{Text: "nothing executed"}, nil
			}
			return core.Reply{Text: "tool failure"}, nil
		}
		batch := []core.ProposedCall{callForTest("ok", "push", `{"value":1}`)}
		if last.Text == "malformed" {
			batch = append(batch, callForTest("bad", "push", "{}"))
		}
		return core.Reply{Calls: batch}, nil
	})
	for _, tt := range []struct {
		input string
		steps int
	}{{"malformed", 2}, {"last step", 1}, {"normal", 2}} {
		e := mustOpen(t, Config{Model: model, Tools: reg, MaxSteps: tt.steps})
		s := mustCreate(t, e, SessionConfig{})
		r, err := s.Chat(ctx, tt.input)
		if err != nil {
			t.Fatal(err)
		}
		switch tt.input {
		case "normal":
			if r.Text != "tool failure" || r.State != "Succeeded" || calls.Load() != 1 {
				t.Fatal(r, calls.Load())
			}
		case "malformed":
			if r.Text != "nothing executed" || r.State != "Succeeded" || calls.Load() != 0 {
				t.Fatal(r, calls.Load())
			}
		case "last step":
			if r.State != "Failed" || calls.Load() != 0 || !strings.Contains(r.Reason, "maximum model steps reached (1)") {
				t.Fatal(tt.input, r, calls.Load())
			}
		}
	}
}

func TestInvalidArgumentsRespectStepBudget(t *testing.T) {
	var count atomic.Int32
	model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		count.Add(1)
		return core.Reply{Calls: []core.ProposedCall{callForTest("bad", "grep", `{"pattern":"onPaste","path":"src"}`)}}, nil
	})
	e := mustOpen(t, Config{Model: model, MaxSteps: 2, Root: t.TempDir(), Toolset: toolset.Only("grep")})
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(integrationContext(t), "search")
	if err != nil || count.Load() != 2 || r.State != "Failed" || !strings.Contains(r.Reason, "maximum model steps reached (2)") {
		t.Fatal(r, err, count.Load())
	}
}

func TestQuestionSurvivesReopen(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		switch calls.Add(1) {
		case 1:
			return core.Reply{Calls: []core.ProposedCall{callForTest("q1", "ask_user", `{"question":"Which branch?"}`)}}, nil
		case 2:
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "tool" || last.Text != `{"answer":"next"}` || last.Parts[0].CallID != "q1" {
				return core.Reply{}, core.ErrInvalid
			}
			return core.Reply{Text: "using next"}, nil
		default:
			return core.Reply{}, core.ErrConflict
		}
	})
	cfg := Config{DataDir: t.TempDir(), Model: model, Toolset: toolset.Of(toolset.Questions)}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(ctx, "switch branch")
	if err != nil || r.WaitReason != "input" || !strings.Contains(r.Reason, "Which branch?") {
		t.Fatal(r, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	run, err := e.Runs().Status(ctx, r.RunID)
	if err != nil || run.WaitReason != "input" {
		t.Fatal(run, err)
	}
	for range 2 {
		if _, err = e.Runs().Append(ctx, r.RunID, "next", Key("reply-1"), Expect(run.Version)); err != nil {
			t.Fatal(err)
		}
	}
	r, err = e.Runs().Wait(ctx, r.RunID)
	if err != nil || r.State != "Succeeded" || r.Text != "using next" || calls.Load() != 2 {
		t.Fatal(r, err, calls.Load())
	}
	events, err := e.Events().Trace(ctx, r.RunID, Page{})
	if err != nil {
		t.Fatal(err)
	}
	var questions int
	for _, ev := range events.Items {
		if ev.Kind == "input.requested" {
			questions++
		}
	}
	if questions != 1 {
		t.Fatal(questions)
	}
}

func TestCancelPendingQuestion(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Calls: []core.ProposedCall{callForTest("q", "ask_user", `{"question":"wait?"}`)}}, nil
	}), Toolset: toolset.Of(toolset.Questions)})
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(ctx, "start")
	if err != nil || r.WaitReason != "input" {
		t.Fatal(r, err)
	}
	status, err := e.Runs().Status(ctx, r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Cancel(ctx, r.RunID, "stop", Expect(status.Version)); err != nil {
		t.Fatal(err)
	}
	done, err := e.Runs().Wait(ctx, r.RunID)
	if err != nil || done.State != "Cancelled" || done.WaitReason != "" {
		t.Fatal(done, err)
	}
	xs, err := list[callRow](ctx, e, "tool_calls")
	if err != nil || len(xs) != 1 || xs[0].Result.State != "Cancelled" {
		t.Fatal(xs, err)
	}
}

func TestDelegatesExtendDefaultAndIsolate(t *testing.T) {
	ctx := integrationContext(t)
	var normal, custom atomic.Int32
	specialized := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if !isChildRequest(r) || len(r.Tools) != 0 || len(r.Messages) != 1 || !slices.ContainsFunc(r.Instructions, func(b prompt.Block) bool {
			return b.ID == "core.inline" && b.Layer == prompt.L2 && b.Content == "<role_instructions>\nprivate review\n</role_instructions>"
		}) {
			return core.Reply{}, fmt.Errorf("unisolated specialist: %+v", r)
		}
		custom.Add(1)
		return core.Reply{Text: `{"summary":"reviewed","evidence":["test:4"]}`}, nil
	})
	main := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if isChildRequest(r) {
			if len(r.Tools) != 4 || len(r.Messages) != 1 || r.Messages[0].Text != "lookup" {
				return core.Reply{}, fmt.Errorf("default inheritance: %+v", r)
			}
			normal.Add(1)
			return core.Reply{Text: `{"summary":"located"}`}, nil
		}
		last := r.Messages[len(r.Messages)-1]
		if !strings.Contains(last.Text, "reviewed") || !strings.Contains(last.Text, "located") {
			return core.Reply{}, fmt.Errorf("missing reports: %s", last.Text)
		}
		return core.Reply{Text: "summarized"}, nil
	})
	e := mustOpen(t, Config{Model: main, Models: ModelResolverFunc(func(ctx context.Context, id string) (core.LanguageModel, error) {
		if id == "audit" {
			return specialized, nil
		}
		return nil, core.ErrNotFound
	}), Root: t.TempDir(), Toolset: toolset.ReadOnly().With(toolset.Delegation)})
	sc := SessionConfig{Delegates: []Delegate{{Name: "qa", When: "check", Prompt: "private review", ModelID: "audit", Toolset: toolset.None()}}}
	s := mustCreate(t, e, sc)
	res, err := s.Chat(ctx, "answer", DelegateTo("default", "lookup"), DelegateTo("qa", "check"))
	if err != nil || res.State != "Succeeded" || res.Text != "summarized" || custom.Load() != 1 || normal.Load() != 1 || res.Usage.Calls != 3 {
		t.Fatal(res, err)
	}
	run, err := e.Runs().Status(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	children, err := e.Agents().List(ctx, run.TaskID)
	if err != nil || len(children) != 2 || children[0].ModelID != "host" || children[1].ModelID != "audit" {
		t.Fatal(children, err)
	}
	if _, err = s.Send(ctx, "test", DelegateTo("typo", "task")); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	sc.Delegates[0].Name = "default"
	if _, err = e.Sessions().Create(ctx, sc); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestModelInitiatedDelegation(t *testing.T) {
	ctx := integrationContext(t)
	var n atomic.Int32
	model := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if isChildRequest(r) {
			return core.Reply{Text: `{"summary":"located-data"}`}, nil
		}
		switch n.Add(1) {
		case 1:
			for _, d := range r.Tools {
				if d.Ref.Name == "agent_spawn" && strings.Contains(string(d.Schema), "default") && strings.Contains(string(d.Schema), "special") {
					return core.Reply{Calls: []core.ProposedCall{callForTest("q1", "agent_spawn", `{"task":"find"}`)}}, nil
				}
			}
			return core.Reply{}, fmt.Errorf("missing delegate list")
		case 2:
			if !strings.Contains(r.Messages[len(r.Messages)-1].Text, "instance_id") {
				return core.Reply{}, fmt.Errorf("missing receipt")
			}
			return core.Reply{Text: "premature"}, nil
		default:
			if !strings.Contains(r.Messages[len(r.Messages)-1].Text, "located-data") {
				return core.Reply{}, fmt.Errorf("missing report")
			}
			return core.Reply{Text: "final"}, nil
		}
	})
	e := mustOpen(t, Config{Model: model, Toolset: toolset.Of(toolset.Delegation)})
	s := mustCreate(t, e, SessionConfig{Delegates: []Delegate{{Name: "special", When: "rare"}}})
	res, err := s.Chat(ctx, "do it")
	if err != nil || res.State != "Succeeded" || res.Text != "final" {
		t.Fatal(res, err)
	}
	xs, err := s.Messages(ctx, Page{})
	if err != nil || len(xs.Items) != 2 {
		t.Fatal(xs, err)
	}
}

func TestDurableTranscriptEventsAndFork(t *testing.T) {
	ctx := integrationContext(t)
	config := Config{DataDir: t.TempDir(), ModelID: "mock/demo"}
	e := mustOpen(t, config)
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(ctx, "hello", Key("entry"))
	if err != nil || r.State != "Succeeded" {
		t.Fatal(r, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, config)
	run, err := e.Runs().ByKey(ctx, "entry")
	if err != nil || run.ID != r.RunID || run.Cursor < 3 {
		t.Fatal(run, err)
	}
	sub, err := e.Events().Subscribe(ctx, run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= run.Cursor; i++ {
		ev, err := sub.Next(ctx)
		if err != nil || ev.Seq != i {
			t.Fatal(ev, err)
		}
	}
	if _, err = sub.Next(ctx); err != io.EOF {
		t.Fatal(err)
	}
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	xs, err := s.Messages(ctx, Page{})
	if err != nil || len(xs.Items) != 2 {
		t.Fatal(xs, err)
	}
	fork, err := s.Fork(ctx, xs.Items[1].ForkPoint)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Chat(ctx, "second"); err != nil {
		t.Fatal(err)
	}
	x, err := fork.Messages(ctx, Page{})
	if err != nil || len(x.Items) != 2 {
		t.Fatal(x, err)
	}
}

func TestApprovalReopenAndExactlyOnce(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	file := filepath.Join(root, "note.txt")
	model := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		if r.Messages[len(r.Messages)-1].Role == "tool" {
			return core.Reply{Text: "written"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{callForTest("w", "write_file", `{"path":"note.txt","content":"test"}`)}}, nil
	})
	cfg := Config{DataDir: t.TempDir(), Model: model, Mode: core.WorkspaceWrite, Root: root, Toolset: toolset.Editor(), Policy: core.AuthorizeFunc(askForWriteForTest)}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	res, err := s.Chat(ctx, "write")
	if err != nil || res.ApprovalID == "" {
		t.Fatal(res, err)
	}
	if _, err = os.Stat(file); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	in := Resolution{ApprovalID: res.ApprovalID, Choice: core.AllowOnce}
	rc, err := e.Approvals().Resolve(ctx, in, Expect(1), Key("approve"))
	if err != nil {
		t.Fatal(err)
	}
	rc2, err := e.Approvals().Resolve(ctx, in, Expect(1), Key("approve"))
	if err != nil || rc2 != rc {
		t.Fatal(rc2, err)
	}
	if _, err = e.Approvals().Resolve(ctx, in, Expect(1)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	done, err := e.Runs().Wait(ctx, res.RunID)
	if err != nil || done.State != "Succeeded" || done.Text != "written" {
		t.Fatal(done, err)
	}
	got, err := os.ReadFile(file)
	if err != nil || string(got) != "test" {
		t.Fatal(string(got), err)
	}
}

func TestCancelStopsActualModel(t *testing.T) {
	ctx := integrationContext(t)
	started := make(chan struct{})
	stopped := make(chan struct{})
	m := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return core.Reply{}, ctx.Err()
	})
	e := mustOpen(t, Config{Model: m})
	s := mustCreate(t, e, SessionConfig{})
	run, err := s.Send(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = e.Runs().Cancel(ctx, run.ID, "stop", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	done, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || done.State != "Cancelled" {
		t.Fatal(done, err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("not stopped")
	}
}
