package local_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Keep both sides of the boundary under the same test-owned directory.
func workspaceSession(t *testing.T, mode core.AccessMode, forced bool) *localSession {
	t.Helper()
	base := t.TempDir()
	for _, name := range []string{"work", "outside"} {
		if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := filepath.EvalSymlinks(filepath.Join(base, "work"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := local.New(local.Config{Root: root, Sandbox: forced})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	t.Cleanup(cancel)
	s := &localSession{root: root, ctx: ctx, runner: r, calls: make(chan core.ProposedCall, 1), results: make(chan core.Message, 1)}
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "tool" {
			select {
			case s.results <- last:
				return core.Reply{Text: "done"}, nil
			default:
				return core.Reply{}, errors.New("duplicate tool response")
			}
		}
		var call core.ProposedCall
		select {
		case call = <-s.calls:
		default:
			return core.Reply{}, errors.New("unexpected model request")
		}
		for _, def := range req.Tools {
			if def.Ref.Name != call.Tool.Name {
				continue
			}
			if def.Ref.Name == "exec_command" {
				if mode == core.ReadOnly {
					t.Error("read-only model offered exec_command")
				}
				var schema struct{ Properties map[string]json.RawMessage }
				if json.Unmarshal(def.Schema, &schema) != nil || schema.Properties["sandbox_permissions"] == nil || schema.Properties["justification"] == nil {
					return core.Reply{}, fmt.Errorf("missing escalation parameters: %s", def.Schema)
				}
			}
			return core.Reply{Calls: []core.ProposedCall{call}}, nil
		}
		// Deliberately propose a hidden command to exercise Core's rejection.
		if mode == core.ReadOnly && call.Tool.Name == "exec_command" {
			return core.Reply{Calls: []core.ProposedCall{call}}, nil
		}
		return core.Reply{}, fmt.Errorf("model not offered %s", call.Tool.Name)
	})
	s.engine, err = app.New(model, app.WithWorkspace(root, mode), app.WithRunner(r), app.WithToolset(toolset.Only("exec_command", "read_file", "write_file")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.engine.Close(); err != nil {
			t.Error(err)
		}
	})
	s.chat, err = s.engine.Session(ctx, "workspace-test")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const outsideLog = "../outside/log.txt"

func workspaceAppend(path string) map[string]any {
	argv := []string{"sh", "-c", "echo started >> " + path + " && echo visible"}
	if runtime.GOOS == "windows" {
		argv = []string{"cmd.exe", "/d", "/c", "(echo started)>>" + filepath.FromSlash(path) + " && echo visible"}
	}
	return map[string]any{"argv": argv, "timeout_ms": 15000}
}

func workspaceFile(t *testing.T, s *localSession, path, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(s.root, path))
	if want == "" && errors.Is(err, os.ErrNotExist) {
		return
	}
	if want == "" || err != nil || strings.ReplaceAll(string(got), "\r\n", "\n") != want {
		t.Fatalf("%s: got %q, err=%v, want %q (empty means absent)", path, got, err, want)
	}
}

func workspaceSettled(t *testing.T, s *localSession, run string) {
	t.Helper()
	if pending, err := s.engine.Approvals().Pending(s.ctx, ""); err != nil || len(pending) != 0 {
		t.Fatalf("unexpected approvals: %+v err=%v", pending, err)
	}
	if reviews, err := s.engine.ApprovalReviews(s.ctx, run, app.Page{}); err != nil || len(reviews.Items) != 0 {
		t.Fatalf("unexpected reviewer: %+v err=%v", reviews, err)
	}
}

func workspaceReceipt(t *testing.T, s *localSession, run string, sandboxed, hint bool) {
	t.Helper()
	result, err := s.engine.Tools().Result(s.ctx, s.finishedCall(t, run))
	var command struct {
		Sandboxed *bool  `json:"sandboxed"`
		Hint      string `json:"sandbox_hint"`
	}
	if err != nil || result.State != "Succeeded" || json.Unmarshal(result.Data, &command) != nil || command.Sandboxed == nil || *command.Sandboxed != sandboxed {
		t.Fatalf("expected sandboxed=%t, result=%s err=%v", sandboxed, result.Data, err)
	}
	if hint && (!strings.Contains(command.Hint, "require_escalated") || !strings.Contains(strings.ToLower(command.Hint), "never retry automatically")) {
		t.Fatalf("missing manual retry warning: %s", result.Data)
	}
}

func TestWorkspaceCommand(t *testing.T) {
	s := workspaceSession(t, core.WorkspaceWrite, false)
	backend := map[string]string{"linux": "/usr/bin/bwrap", "darwin": "/usr/bin/sandbox-exec"}[runtime.GOOS]
	if backend != "" {
		if _, err := os.Stat(backend); errors.Is(err, os.ErrNotExist) {
			const code = "sandbox_unavailable"
			out := s.call(t, "exec_command", workspaceAppend("log.txt"), code)
			workspaceFile(t, s, "log.txt", "")
			workspaceSettled(t, s, out.run)
			result, err := s.engine.Tools().Result(s.ctx, s.finishedCall(t, out.run))
			if err != nil || result.State != "Failed" || result.Failure == nil || *result.Failure != (core.Failure{Code: code, Reason: code}) ||
				(len(result.Data) != 0 && string(result.Data) != "null") {
				t.Fatalf("expected sandbox launch refusal: %+v err=%v", result, err)
			}
			return
		} else if err != nil {
			t.Fatal(err)
		}
	}
	out := s.call(t, "exec_command", workspaceAppend("log.txt"), "")
	out.checkExit(t, 0)
	if strings.TrimSpace(out.Output) != "visible" {
		t.Fatalf("output=%q", out.Output)
	}
	workspaceFile(t, s, "log.txt", "started\n")
	workspaceSettled(t, s, out.run)
	workspaceReceipt(t, s, out.run, true, false)

	// The shell computes the target at runtime. The OS must enforce the
	// boundary after the first append, and no retry may repeat that append.
	argv := []string{"sh", "-c", `echo started >> attempts && echo escaped >> "$PWD/../outside/log.txt"`}
	if runtime.GOOS == "windows" {
		argv = []string{"cmd.exe", "/d", "/c", `(echo started)>>attempts && (echo escaped)>>%CD%\..\outside\log.txt`}
	}
	failed := s.call(t, "exec_command", map[string]any{"argv": argv}, "")
	workspaceFile(t, s, "attempts", "started\n")
	workspaceFile(t, s, outsideLog, "")
	if failed.State != "Exited" || failed.Exit == nil || *failed.Exit == 0 {
		t.Fatalf("sandbox did not block write: %+v", failed)
	}
	workspaceSettled(t, s, failed.run)
	workspaceReceipt(t, s, failed.run, true, true)
}

func workspacePropose(t *testing.T, s *localSession, args map[string]any) (app.RunResult, []byte) {
	t.Helper()
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	s.calls <- core.ProposedCall{CallID: "append", Tool: core.ToolRef{Name: "exec_command"}, Args: data}
	run, err := s.chat.Chat(s.ctx, "Append one line")
	if err != nil {
		t.Fatal(err)
	}
	return run, data
}

func TestWorkspaceAppApproval(t *testing.T) {
	for _, kind := range []string{"outside", "explicit"} {
		t.Run(kind, func(t *testing.T) {
			s := workspaceSession(t, core.WorkspaceWrite, false)
			path := outsideLog
			if kind == "explicit" {
				path = "explicit.txt"
			} // Only the flag can trigger approval here.
			args := workspaceAppend(path)
			if kind == "explicit" {
				args["sandbox_permissions"] = "require_escalated"
				args["justification"] = "Verify a one-time host write for the integration test."
			}
			var previous string
			want := ""
			for i, choice := range []core.Choice{core.Deny, core.AllowOnce, core.Deny} {
				run, data := workspacePropose(t, s, args)
				workspaceFile(t, s, path, want)
				pending, err := s.engine.Approvals().Pending(s.ctx, "")
				if err != nil || len(pending) != 1 || run.WaitReason != "approval" || run.ApprovalID == "" || pending[0].ID != run.ApprovalID || run.ApprovalID == previous {
					t.Fatalf("turn %d: run=%+v pending=%+v err=%v", i, run, pending, err)
				}
				ap := pending[0]
				previous = ap.ID
				var gotArgs, wantArgs any
				risk := strings.ToLower(ap.Risk)
				if !ap.WorkspaceEscalation || ap.Root != s.root || ap.Purpose != "exec_command" ||
					!strings.Contains(risk, "outside") || !strings.Contains(risk, "sandbox") || !strings.Contains(risk, "once") ||
					json.Unmarshal([]byte(ap.Command), &gotArgs) != nil || json.Unmarshal(data, &wantArgs) != nil || !reflect.DeepEqual(gotArgs, wantArgs) {
					t.Fatalf("incomplete approval: %+v want args=%s", ap, data)
				}
				before, err := s.engine.Tools().Result(s.ctx, ap.CallID)
				if err != nil || before.State != "Pending" || before.ApprovalID != ap.ID || before.ActionID == "" {
					t.Fatalf("pending result=%+v err=%v", before, err)
				}
				if _, err := s.runner.Reconcile(s.ctx, before.ActionID); !errors.Is(err, core.ErrOutcomeUnknown) {
					t.Fatalf("premature runner receipt: %v", err)
				}
				resolution := app.Resolution{ApprovalID: ap.ID, Choice: choice}
				opts := []app.Option{app.Expect(ap.Version), app.Key("resolve-" + ap.ID)}
				receipt, err := s.engine.Approvals().Resolve(s.ctx, resolution, opts...)
				if err != nil {
					t.Fatal(err)
				}
				done, err := s.engine.Runs().Wait(s.ctx, run.RunID)
				if err != nil || done.State != "Succeeded" || done.Text != "done" {
					t.Fatalf("resume=%+v err=%v", done, err)
				}
				var msg core.Message
				select {
				case msg = <-s.results:
				default:
					t.Fatal("missing tool reply")
				}
				var reply localReply
				if len(msg.Parts) != 1 || msg.Parts[0].CallID != "append" || msg.Parts[0].Failed != (choice == core.Deny) || json.Unmarshal([]byte(msg.Text), &reply) != nil {
					t.Fatalf("tool reply=%+v", msg)
				}
				after, err := s.engine.Actions().Reconcile(s.ctx, before.ActionID)
				if err != nil || after.CallID != ap.CallID || after.ActionID != before.ActionID {
					t.Fatalf("reconcile=%+v err=%v", after, err)
				}
				if choice == core.AllowOnce {
					want = "started\n"
					reply.checkExit(t, 0)
					workspaceReceipt(t, s, run.RunID, false, false)
					if receipt.State != "Approved" || after.State != "Succeeded" || strings.TrimSpace(reply.Output) != "visible" || s.finishedCall(t, run.RunID) != ap.CallID {
						t.Fatalf("approval=%+v result=%+v reply=%+v", receipt, after, reply)
					}
					workspaceFile(t, s, path, want)
					if replay, err := s.engine.Approvals().Resolve(s.ctx, resolution, opts...); err != nil || replay != receipt {
						t.Fatalf("replay=%+v err=%v", replay, err)
					}
				} else {
					if receipt.State != "Denied" || after.State != "Denied" || reply.Error != "denied" {
						t.Fatalf("denial=%+v result=%+v reply=%+v", receipt, after, reply)
					}
					if _, err := s.runner.Reconcile(s.ctx, before.ActionID); !errors.Is(err, core.ErrOutcomeUnknown) {
						t.Fatalf("denied command dispatched: %v", err)
					}
				}
				workspaceFile(t, s, path, want)
				workspaceSettled(t, s, run.RunID)
			}
		})
	}
}

func TestWorkspaceReadOnly(t *testing.T) {
	s := workspaceSession(t, core.ReadOnly, false)
	run, _ := workspacePropose(t, s, workspaceAppend("blocked.txt"))
	workspaceFile(t, s, "blocked.txt", "")
	if run.State != "Failed" || run.ApprovalID != "" || len(s.calls) != 0 {
		t.Fatalf("hidden command proposal: %+v", run)
	}
	workspaceSettled(t, s, run.RunID)
}

func TestWorkspaceForcedSandbox(t *testing.T) {
	s := workspaceSession(t, core.WorkspaceWrite, true)
	args := workspaceAppend(outsideLog)
	for _, explicit := range []bool{false, true} {
		if explicit {
			args["sandbox_permissions"] = "require_escalated"
			args["justification"] = "Write to the adjacent test directory."
		}
		out := s.call(t, "exec_command", args, "denied")
		workspaceFile(t, s, outsideLog, "")
		workspaceSettled(t, s, out.run)
	}
}

func TestWorkspaceFileTools(t *testing.T) {
	s := workspaceSession(t, core.WorkspaceWrite, false)
	args := map[string]string{"path": "note.txt", "content": "unchanged"}
	write := s.call(t, "write_file", args, "")
	read := s.call(t, "read_file", map[string]string{"path": "note.txt"}, "")
	if read.Content != "unchanged" || read.Truncated || read.Version != "" || write.Version != "" {
		t.Fatalf("write=%+v read=%+v", write, read)
	}
	var version string
	for i, run := range []string{write.run, read.run} {
		result, err := s.engine.Tools().Result(s.ctx, s.finishedCall(t, run))
		var host struct {
			Version  string
			Previous string `json:"previous_version"`
		}
		if err != nil || result.State != "Succeeded" || json.Unmarshal(result.Data, &host) != nil || host.Version == "" ||
			i == 0 && host.Previous != "absent" || i == 1 && host.Version != version {
			t.Fatalf("host result=%s err=%v", result.Data, err)
		}
		version = host.Version
	}
	workspaceFile(t, s, "note.txt", "unchanged")
	args["path"] = outsideLog
	denied := s.call(t, "write_file", args, "denied")
	workspaceFile(t, s, outsideLog, "")
	for _, run := range []string{write.run, read.run, denied.run} {
		workspaceSettled(t, s, run)
	}
}
