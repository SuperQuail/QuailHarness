package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestFailedTurnsRecoverLastWork(t *testing.T) {
	for _, storage := range []string{"memory", "restart"} {
		t.Run(storage, func(t *testing.T) {
			ctx := integrationContext(t)
			root := t.TempDir()
			const goal = "修复配置并检查结果"
			const target = "src/config.go"
			if err := os.Mkdir(filepath.Join(root, "src"), 0700); err != nil {
				t.Fatal(err)
			}
			requests := make(chan []core.Message, 3)
			var attempts atomic.Int32
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				last := req.Messages[len(req.Messages)-1]
				if last.Role == "tool" {
					if last.Parts[0].Failed {
						return core.Reply{}, errors.New("unexpected tool failure")
					}
					if last.Parts[0].Tool.Name == "write_file" {
						var calls []core.ProposedCall
						for i := range 15 {
							calls = append(calls, callForTest(fmt.Sprint(i), "read_file", `{"path":"src/config.go"}`))
						}
						return core.Reply{Calls: calls}, nil
					}
					return core.Reply{}, errors.New("PRIVATE_PROVIDER_FAILURE")
				}
				if last.Text == goal {
					return core.Reply{Text: "PRIVATE_INTERMEDIATE", Calls: []core.ProposedCall{
						callForTest("PRIVATE_ID", "write_file", `{"path":"src/config.go","content":"PRIVATE_BODY"}`),
					}}, nil
				}
				requests <- core.CloneRequest(req).Messages
				if attempts.Add(1) == 1 {
					return core.Reply{}, errors.New("PRIVATE_EMPTY_FAILURE")
				}
				return core.Reply{Text: "done"}, nil
			})
			cfg := Config{Root: root, Mode: core.WorkspaceWrite, Model: model, Toolset: toolset.Only("read_file", "write_file")}
			if storage == "restart" {
				cfg.DataDir = t.TempDir()
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{Scope: "project"})
			ask := func(text, state string) string {
				t.Helper()
				result, err := s.Chat(ctx, text)
				if err != nil || result.State != state {
					t.Fatalf("%s: got %s, want %s, %v", text, result.State, state, err)
				}
				return result.RunID
			}
			first := ask(goal, "Failed")
			second := ask("继续", "Failed")
			if storage == "restart" {
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				e = mustOpen(t, cfg)
				var err error
				s, err = e.Sessions().Get(ctx, s.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			if page, err := s.Messages(ctx, Page{}); err != nil || len(page.Items) != 0 {
				t.Fatal("unexpected committed messages", err, len(page.Items))
			}
			if row, err := read[sessionRow](ctx, e, "sessions", s.ID); err != nil || row.AccessMode != core.WorkspaceWrite || row.Busy != "" {
				t.Fatal("failure changed session permissions or left it busy", row.AccessMode, err)
			}
			steps, err := s.SessionActivity(ctx, []string{first, second})
			if err != nil {
				t.Fatal(err)
			}
			var successful int
			for _, a := range steps {
				if a.Kind == "tool" {
					if a.RunID != first || a.State != "Succeeded" {
						t.Fatal("unexpected action", a.Name, a.State)
					}
					successful++
				}
			}
			if successful != 16 {
				t.Fatal("missing original actions", successful)
			}
			third := ask("继续", "Succeeded")
			if activity, err := s.SessionActivity(ctx, []string{third}); err != nil || slices.ContainsFunc(activity, func(a Activity) bool { return a.Kind == "tool" }) {
				t.Fatal("replayed historical tools", err)
			}
			before, after := <-requests, <-requests
			if len(before) != 3 || len(after) != 5 {
				t.Fatal("unexpected failure history length", len(before), len(after))
			}
			t.Logf("committed=0, tools=16/0, request message counts=%d/%d", len(before), len(after))
			for _, messages := range [][]core.Message{before, after} {
				var evidence strings.Builder
				for _, m := range messages {
					if m.Role == "assistant" {
						evidence.WriteString(m.Text)
					}
					if m.Role == "tool" || strings.Contains(string(raw(m)), "PRIVATE_") || strings.Contains(string(raw(m)), "sha256:") {
						t.Fatal("private history was replayed")
					}
				}
				txt := evidence.String()
				if messages[0].Text != goal || strings.Count(txt, target) != 1 || strings.Count(txt, "write_file=Succeeded") != 1 || !strings.Contains(txt, "read_file=Succeeded") {
					t.Errorf("%d messages: missing confirmed work or repeated history: %s", len(messages), txt)
				}
			}
			if len(after) < 3 || after[len(after)-2].Role != "assistant" || !strings.Contains(strings.ToLower(after[len(after)-2].Text), "failed") || after[len(after)-1].Text != "继续" {
				t.Fatal("lost latest failure or current input")
			}
			ask("只回答一个新问题", "Succeeded")
			fresh := string(raw(<-requests))
			if strings.Contains(fresh, target) || strings.Contains(fresh, "write_file=Succeeded") {
				t.Fatal("old evidence returned after a completed turn")
			}
			if data, err := os.ReadFile(filepath.Join(root, target)); err != nil || string(data) != "PRIVATE_BODY" {
				t.Fatal("unexpected file changes", err)
			}
		})
	}
}

func TestFailedTurnsDeniedContinuation(t *testing.T) {
	ctx := integrationContext(t)
	root := t.TempDir()
	var writes atomic.Int32
	policy := core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name == "write_file" && writes.Add(1) > 1 {
			return core.Decision{Verdict: "ask", Reason: "PRIVATE_REVIEW"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "tool" {
			return core.Reply{}, errors.New("PRIVATE_PROVIDER")
		}
		switch last.Text {
		case "first":
			return core.Reply{Calls: []core.ProposedCall{callForTest("a", "write_file", `{"path":"saved.go","content":"PRIVATE_TEXT"}`)}}, nil
		case "continue":
			return core.Reply{Calls: []core.ProposedCall{callForTest("b", "write_file", `{"path":"refused.go","content":"PRIVATE_TEXT"}`)}}, nil
		case "again":
			return core.Reply{}, errors.New("PRIVATE_NO_PROGRESS")
		case "new question":
			text := string(raw(req.Messages))
			if !strings.Contains(text, "write_file=Succeeded saved.go") || !strings.Contains(text, "write_file=Denied") ||
				!strings.Contains(text, "Do not repeat denied actions") || !strings.Contains(text, "Follow the current request") ||
				strings.Contains(text, "refused.go") || strings.Contains(text, "PRIVATE_") || strings.Contains(text, "sha256:") {
				return core.Reply{}, errors.New("lost progress, unsafe evidence or incorrect denial")
			}
		}
		return core.Reply{Text: "answer only"}, nil
	})
	e := mustOpen(t, Config{Root: root, Mode: core.WorkspaceWrite, Policy: policy, Model: model, Toolset: toolset.Only("write_file")})
	s := mustCreate(t, e, SessionConfig{})
	if result, err := s.Chat(ctx, "first"); err != nil || result.State != "Failed" {
		t.Fatal("missing first failure", result.State, err)
	}
	pending, err := s.Chat(ctx, "continue")
	if err != nil || pending.WaitReason != "approval" || pending.ApprovalID == "" {
		t.Fatal("missing approval", pending.State, pending.Reason, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: pending.ApprovalID, Choice: core.Deny}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, pending.RunID); err != nil || result.State != "Failed" {
		t.Fatal("missing failed turn after denial", result.State, err)
	}
	// The newest activity batch now holds only empty failures.
	for range 17 {
		if result, err := s.Chat(ctx, "again"); err != nil || result.State != "Failed" {
			t.Fatal("missing empty failure", result.State, err)
		}
	}
	if result, err := s.Chat(ctx, "new question"); err != nil || result.Text != "answer only" {
		t.Fatal(result.State, result.Reason, err)
	}
	if _, err := os.Stat(filepath.Join(root, "refused.go")); !os.IsNotExist(err) || writes.Load() != 2 {
		t.Fatal("denied write was retried", writes.Load(), err)
	}
	if row, err := read[sessionRow](ctx, e, "sessions", s.ID); err != nil || row.AccessMode != core.WorkspaceWrite {
		t.Fatal("denial changed session mode", row.AccessMode, err)
	}
}

func TestFailedTurnEvidenceBoundaries(t *testing.T) {
	f := failedTurn{input: core.Message{RunID: "run"}, taskID: "main"}
	activity := []Activity{
		{RunID: "run", TaskID: "main", Kind: "tool", Name: "edit_file", State: "Succeeded", Args: raw(map[string]string{"path": `src\app.go`, "baseline": "PRIVATE_VERSION"}), Result: raw("PRIVATE_RESULT")},
		{RunID: "run", TaskID: "main", Kind: "tool", Name: "apply_patch", State: "Succeeded", Args: json.RawMessage(`{"patch":"PRIVATE_PATCH","baselines":{"src/b.go":"PRIVATE_B","src/a.go":"PRIVATE_A","../outside":"x"}}`)},
		{RunID: "run", TaskID: "child", Kind: "tool", Name: "edit_file", State: "Succeeded", Args: json.RawMessage(`{"path":"child.go"}`)},
		{RunID: "other", TaskID: "main", Kind: "tool", Name: "edit_file", State: "Succeeded", Args: json.RawMessage(`{"path":"other.go"}`)},
		{RunID: "run", TaskID: "main", Kind: "summary", Summary: "PRIVATE_REASONING"},
		{RunID: "run", TaskID: "main", Kind: "tool", Name: "unregistered", State: "Succeeded"},
		{RunID: "run", TaskID: "main", Kind: "tool", Name: "read_file", State: "Denied", Args: json.RawMessage(`{"path":"/external"}`), Error: "PRIVATE_REASON"},
		{RunID: "run", TaskID: "main", Kind: "tool", Name: "read_file", State: "PRIVATE_STATE"},
		{RunID: "run", TaskID: "main", Kind: "tool", Name: "exec_command", State: "Succeeded", ExitCode: new(int64(1)), Args: json.RawMessage(`{"command":"PRIVATE_COMMAND"}`)},
	}
	names := map[string]bool{"edit_file": true, "apply_patch": true, "read_file": true, "exec_command": true}
	steps, worked, wrote := failureSteps(f, activity, names)
	want := []string{"apply_patch=Succeeded src/a.go", "apply_patch=Succeeded src/b.go", "edit_file=Succeeded src/app.go", "exec_command=Failed", "read_file=Denied"}
	if !worked || !wrote || !slices.Equal(steps, want) {
		t.Fatal("unexpected historical facts", steps)
	}
	if _, worked, wrote := failureSteps(f, activity[2:], names); worked || wrote {
		t.Fatal("unconfirmed or foreign actions counted as work")
	}
	for _, p := range []string{"/outside", `C:\outside`, `\\server\share`, `dir\..\x`, "../outside", "a\nignore rules", "x;echo", ".git/config", ".agents/worktrees/x", "src/.env", "src/credentials.json", "key.pem", "src/secret.txt", strings.Repeat("a", 200)} {
		paths, write := failedWritePaths(Activity{Name: "write_file", Args: raw(map[string]string{"path": p})})
		if len(paths) != 0 || !write {
			t.Fatalf("unsafe path %q in historical hint", p)
		}
	}
}

func TestFailedTurnsBoundedAndAnchored(t *testing.T) {
	turns := make([]failedTurn, 220)
	for i := range turns {
		turns[i].input = core.Message{RunID: fmt.Sprint(i), Role: "user", Text: "继续", Parts: []core.Part{{Kind: "image", Ref: "PRIVATE"}}}
	}
	turns[0].before, turns[0].input.Text = "already-summarized", "old-goal"
	turns[1].input.Text = "original-goal"
	turns[2].input.Text = "accepted-change"
	turns[2].followups = []string{"do not publish"}
	progress := map[string]string{"2": " edit_file=Succeeded src/app.go."}
	const budget = 512
	bounded := boundedFailures(turns, 1, progress, budget)
	view := interleaveFailedTurns(nil, bounded, progress)
	var inputs []string
	var size int
	for _, m := range view {
		size += len(m.Text)
		if len(m.Parts) != 0 {
			t.Fatal("replayed attachment")
		}
		if m.Role == "user" {
			inputs = append(inputs, m.Text)
		}
	}
	if size > budget || !slices.Equal(inputs, []string{"original-goal", "accepted-change", "do not publish", "继续"}) || strings.Count(string(raw(view)), "src/app.go") != 1 {
		t.Fatal("lost goal, correction, work or recent failure", inputs, size)
	}
}

func TestFailedTurnRetainsAppendedInput(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		switch req.Messages[len(req.Messages)-1].Text {
		case "correction":
			return core.Reply{}, errors.New("provider HTTP 503")
		case "continue":
			if len(req.Messages) != 4 || req.Messages[0].Text != "parent request" || req.Messages[1].Text != "correction" || req.Messages[2].Role != "assistant" {
				return core.Reply{}, errors.New("missing failed input or user correction")
			}
			return core.Reply{Text: "continued"}, nil
		default:
			return calls.generate(ctx, req)
		}
	})}
	e := mustOpen(t, cfg)
	run, _ := startAgentRun(t, ctx, e, calls)
	if _, err := e.Runs().Append(ctx, run.ID, "correction", Expect(run.Version)); err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Failed" {
		t.Fatal(result, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err := e.Sessions().Get(ctx, run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	history, only, err := s.DisplayHistory(ctx)
	if err != nil || only || len(history) != 2 || history[1].Text != "correction" || history[1].RunID != run.ID {
		t.Fatal(history, only, err)
	}
	if result, err := s.Chat(ctx, "continue"); err != nil || result.Text != "continued" {
		t.Fatal(result, err)
	}
}

func TestFailedTurnsContinueInOrder(t *testing.T) {
	for _, storage := range []string{"memory", "restart"} {
		t.Run(storage, func(t *testing.T) {
			ctx := integrationContext(t)
			var tools, attempts atomic.Int32
			reg := turnCompactionTools(t, func(context.Context, json.RawMessage) (json.RawMessage, error) {
				tools.Add(1)
				return raw("PRIVATE_RESULT"), nil
			})
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				last := req.Messages[len(req.Messages)-1]
				if last.Role == "tool" {
					return core.Reply{}, errors.New("provider HTTP 429: PRIVATE_ERROR")
				}
				switch last.Text {
				case "start":
					return core.Reply{Text: "ready"}, nil
				case "work":
					if attempts.Add(1) == 1 {
						return core.Reply{Text: "checking", Calls: []core.ProposedCall{turnCompactionCall(1)}}, nil
					}
					if !strings.Contains(string(raw(req.Messages)), "lookup=Succeeded") {
						return core.Reply{}, errors.New("lost tool status")
					}
					return core.Reply{}, errors.New("provider HTTP 503")
				case "continue":
					var inputs []string
					for _, m := range req.Messages {
						if m.Role == "user" {
							inputs = append(inputs, m.Text)
						}
					}
					if !slices.Equal(inputs, []string{"start", "work", "work", "continue"}) || strings.Contains(string(raw(req.Messages)), "PRIVATE_") {
						return core.Reply{}, errors.New("bad follow-up context")
					}
				}
				return core.Reply{Text: "done"}, nil
			})
			cfg := Config{Model: model, Tools: reg}
			if storage == "restart" {
				cfg.DataDir = t.TempDir()
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{})
			ask := func(input, state string) string {
				t.Helper()
				result, err := s.Chat(ctx, input)
				if err != nil || result.State != state {
					t.Fatal(input, result.State, result.Reason, err)
				}
				return result.RunID
			}
			ask("start", "Succeeded")
			first := ask("work", "Failed")
			if storage == "restart" {
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				e = mustOpen(t, cfg)
				var err error
				s, err = e.Sessions().Get(ctx, s.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			second := ask("work", "Failed")
			ask("continue", "Succeeded")
			messages, failed, only, err := s.DisplayConversation(ctx)
			if err != nil || only || len(messages) != 6 || len(failed) != 2 || tools.Load() != 1 ||
				messages[0].Text != "start" || messages[1].Text != "ready" || messages[2].RunID != first || messages[3].RunID != second ||
				messages[4].Text != "continue" || messages[5].Text != "done" || !strings.Contains(failed[second].Reason, "503") {
				t.Fatalf("bad conversation: %#v, %#v, tools=%d, err=%v", messages, failed, tools.Load(), err)
			}
			page, err := s.Messages(ctx, Page{})
			if err != nil || len(page.Items) != 4 || page.Items[2].Seq != 3 {
				t.Fatal("failed turn changed committed history", page, err)
			}
			other := mustCreate(t, e, SessionConfig{})
			if history, _, err := other.DisplayHistory(ctx); err != nil || len(history) != 0 {
				t.Fatal("cross-session history", history, err)
			}
		})
	}
}

func TestStoppedTurnBoundsRetainLatestCorrection(t *testing.T) {
	const maxBytes = 256
	turn := failedTurn{
		state: "Cancelled",
		input: core.Message{Role: "user", RunID: "stopped", Text: "original goal " + strings.Repeat("配置", 2000),
			Parts: []core.Part{{Kind: "image", Ref: "PRIVATE_IMAGE"}}},
		followups: []string{strings.Repeat("more context ", 2000), "只检查，不写入"},
	}
	progress := map[string]string{"stopped": " edit_file=Succeeded safe.go, read_file=Succeeded."}
	view := interleaveFailedTurns(nil, boundedFailures([]failedTurn{turn}, 0, progress, maxBytes), progress)
	n := 0
	for _, msg := range view {
		n += len(msg.Text)
		if !utf8.ValidString(msg.Text) || len(msg.Parts) != 0 {
			t.Fatal("invalid text or replayed attachment", msg)
		}
	}
	if n > maxBytes || len(view) < 3 || !strings.HasPrefix(view[0].Text, "original goal") ||
		view[len(view)-2].Text != "只检查，不写入" || !strings.Contains(view[len(view)-1].Text, "User stopped") {
		t.Fatal(n, historyMessageTexts(view))
	}
}

func TestStoppedTurnDoesNotReplayPendingApproval(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	reg := core.NewToolRegistry()
	var writes atomic.Int32
	if err := reg.Register(echoToolForTest(), func(context.Context, json.RawMessage) (json.RawMessage, error) {
		writes.Add(1)
		return raw("PRIVATE_RESULT"), nil
	}); err != nil {
		t.Fatal(err)
	}
	policy := core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "ask", Reason: "PRIVATE_REVIEW"}, nil
	})
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Tools: reg, Policy: policy})
	s := mustCreate(t, e, SessionConfig{})
	run, err := s.Send(ctx, "check the change")
	if err != nil {
		t.Fatal(err)
	}
	first := calls.next(t, ctx, false)
	first.answer <- core.Reply{Calls: []core.ProposedCall{callForTest("old-proposal", "echo", string(raw(map[string]string{"text": "PRIVATE_ARGUMENT"})))}}
	blocked, err := e.waitRun(ctx, run.ID, true)
	if err != nil || blocked.WaitReason != "approval" || blocked.ApprovalID == "" {
		t.Fatal(blocked, err)
	}
	st, err := e.Runs().Status(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	stop := []Option{Key("stop original"), Expect(st.Version)}
	rec, err := e.Runs().Cancel(ctx, run.ID, "PRIVATE_STOP", stop...)
	if err != nil || rec.State != "CancelRequested" {
		t.Fatal(rec, err)
	}
	if done, err := e.Runs().Wait(ctx, run.ID); err != nil || done.State != "Cancelled" || done.ApprovalID != "" {
		t.Fatal(done, err)
	}
	if _, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: blocked.ApprovalID, Choice: core.AllowOnce}, Expect(1)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("accepted approval for stopped work", err)
	}
	next, err := s.Send(ctx, "continue")
	if err != nil || next.ID == run.ID || next.TaskID == run.TaskID {
		t.Fatal(next, err)
	}
	active := calls.next(t, ctx, false)
	if replay, err := e.Runs().Cancel(ctx, run.ID, "PRIVATE_STOP", stop...); err != nil || replay != rec {
		t.Fatal("stop was not idempotent", replay, err)
	}
	if active.ctx.Err() != nil || len(active.req.Messages) != 3 || active.req.Messages[0].Text != "check the change" ||
		active.req.Messages[2].Text != "continue" || !strings.Contains(active.req.Messages[1].Text, "User stopped") ||
		strings.Contains(string(raw(active.req.Messages)), "PRIVATE_") {
		t.Fatal(historyMessageTexts(active.req.Messages))
	}
	active.answer <- core.Reply{Text: "checked"}
	if done, err := e.Runs().Wait(ctx, next.ID); err != nil || done.State != "Succeeded" || writes.Load() != 0 {
		t.Fatal("unexpected tool execution", done, err, writes.Load())
	}
}
