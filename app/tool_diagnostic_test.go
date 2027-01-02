package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestCommandFailureReachesModelWithSibling(t *testing.T) {
	for _, tc := range []struct {
		code, phase, cause string
		err                error
	}{
		{"checkpoint_timeout", "checkpoint", "", core.ErrCheckpointTimeout},
		{"checkpoint_failed", "checkpoint", "missing_path", fmt.Errorf("%w: PRIVATE_DIR: %w", local.ErrCheckpointFailed, fs.ErrNotExist)},
		{"queue_timeout", "queue", "", core.ErrQueueTimeout},
		{"process_start_failed", "launch", "access_denied", fmt.Errorf("%w: PRIVATE_ARG: %w", local.ErrProcessStart, fs.ErrPermission)},
		{"operation_failed", "execution", "", errors.New("PRIVATE_HOST_ERROR")},
	} {
		t.Run(tc.code, func(t *testing.T) {
			ctx := integrationContext(t)
			n := 0
			runner := core.RunnerFunc(func(_ context.Context, c core.ToolContext) (json.RawMessage, error) {
				if c.Call.Tool.Name == "list_dir" {
					return raw(map[string]any{"names": []string{"visible.txt"}}), nil
				}
				return nil, tc.err
			})
			model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
				n++
				if n == 1 {
					return diagnosticBatch(), nil
				}
				a, b := r.Messages[len(r.Messages)-2], r.Messages[len(r.Messages)-1]
				if a.Role != "tool" || b.Role != "tool" || a.Parts[0].Failed || !b.Parts[0].Failed || !strings.Contains(a.Text, "visible.txt") || strings.Contains(b.Text, "PRIVATE_") {
					return core.Reply{}, errors.New("unsafe or missing receipt")
				}
				var issue map[string]any
				if json.Unmarshal([]byte(b.Text), &issue) != nil || issue["error"] != tc.code || issue["phase"] != tc.phase || issue["reason"] == nil || issue["next"] == nil || issue["retry"] == nil ||
					tc.cause != "" && issue["reason_code"] != tc.cause || tc.phase != "execution" && issue["started"] != false {
					return core.Reply{}, fmt.Errorf("incomplete model diagnostic: %s", b.Text)
				}
				body, err := (&responsesModel{}).encode(r)
				if err != nil {
					return core.Reply{}, err
				}
				payload := body.Input[len(body.Input)-1].(map[string]string)["output"]
				if !strings.Contains(payload, tc.code) || !strings.Contains(payload, `"failed":true`) {
					return core.Reply{}, errors.New("missing wire error")
				}
				return core.Reply{Text: "handled"}, nil
			})
			e := mustOpen(t, Config{Root: t.TempDir(), DataDir: t.TempDir(), Mode: core.FullAccess, Runner: runner, Model: model, Toolset: toolset.Of(toolset.Files, toolset.Commands)})
			s := mustCreate(t, e, SessionConfig{})
			r, err := s.Chat(ctx, "test")
			if err != nil || r.State != "Succeeded" || n != 2 || r.Text != "handled" {
				t.Fatal(err, r.State, r.Reason, n)
			}
			rows, err := s.SessionActivity(ctx, []string{r.RunID})
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range rows {
				if a.Name == "exec_command" && a.Error == tc.code && a.ErrorReason == tc.cause {
					return
				}
			}
			t.Fatal("activity lost command diagnostic", rows)
		})
	}
}

func diagnosticBatch() core.Reply {
	return core.Reply{Calls: []core.ProposedCall{
		callForTest("first", "list_dir", `{"path":"."}`),
		callForTest("second", "exec_command", `{"argv":["PRIVATE_COMMAND"]}`),
	}}
}

func TestDelegationAdmissionFeedback(t *testing.T) {
	for _, tc := range []struct {
		reason          string
		total, parallel int
	}{
		{"child_capacity", 1, 4},
		{"child_concurrency", 4, 1},
		{"parallel_workspace", 4, 4},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			release := make(chan struct{})
			var seen bool
			parentCalls := 0
			model := core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
				if isChildRequest(r) {
					select {
					case <-release:
						return core.Reply{Text: "child done"}, nil
					case <-ctx.Done():
						return core.Reply{}, ctx.Err()
					}
				}
				parentCalls++
				switch parentCalls {
				case 1:
					return core.Reply{Calls: []core.ProposedCall{
						callForTest("first", "agent_spawn", `{"task":"first"}`),
						callForTest("second", "agent_spawn", `{"task":"second"}`),
					}}, nil
				case 2:
					close(release)
					for _, m := range r.Messages {
						if m.Role == "tool" && m.Parts[0].CallID == "second" {
							seen = m.Parts[0].Failed && strings.Contains(m.Text, tc.reason) && !strings.Contains(m.Text, "maximum model steps")
						}
					}
				}
				return core.Reply{Text: "done"}, nil
			})
			e := mustOpen(t, Config{Root: t.TempDir(), Mode: core.FullAccess, Toolset: toolset.Of(toolset.Delegation, toolset.Edits), Model: model, MaxParallel: tc.parallel, MaxChildren: tc.total})
			r, err := mustCreate(t, e, SessionConfig{}).Chat(integrationContext(t), "delegate")
			if err != nil || r.State != "Succeeded" || !seen {
				t.Fatal("missing specific delegation failure", err, r.State, r.Reason)
			}
		})
	}
}

func TestCommandPolicyReasonIsSafe(t *testing.T) {
	for _, tc := range []struct{ reason, key string }{
		{"sandbox escalation unavailable under automatic review", "review_escalation"},
		{"PRIVATE_POLICY_ARGS", "policy_denied"},
	} {
		runner := &workspaceTestRunner{verdict: "allow"}
		cfg := workspaceTestConfig(runner)
		cfg.Policy = core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
			return core.Decision{Verdict: "deny", Reason: tc.reason}, nil
		})
		cfg.Model = core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
			m := r.Messages[len(r.Messages)-1]
			if m.Role != "tool" {
				return core.Reply{Calls: diagnosticBatch().Calls[1:]}, nil
			}
			if !m.Parts[0].Failed || !strings.Contains(m.Text, tc.key) || strings.Contains(m.Text, "PRIVATE_") {
				return core.Reply{}, errors.New("policy explanation missing or confidential")
			}
			return core.Reply{Text: "blocked"}, nil
		})
		e := mustOpen(t, cfg)
		r, err := mustCreate(t, e, SessionConfig{}).Chat(integrationContext(t), "test")
		if err != nil || r.Text != "blocked" || len(runner.runs) != 0 {
			t.Fatal(err, r.State, r.Reason, len(runner.runs))
		}
	}
}

func TestUnknownBatchContinuesWithOnlyVerifiedProgress(t *testing.T) {
	ctx := integrationContext(t)
	n, executions := 0, 0
	runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		if tc.Call.Tool.Name == "list_dir" {
			return raw(map[string]string{"name": "PRIVATE_FILE"}), nil
		}
		executions++
		return nil, errors.Join(core.ErrOutcomeUnknown, errors.New("PRIVATE_FAILURE"))
	})
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		n++
		if n == 1 {
			return diagnosticBatch(), nil
		}
		text := string(raw(r.Messages))
		if strings.Contains(text, "PRIVATE_") || !strings.Contains(text, "exec_command=Unknown") || !strings.Contains(text, "list_dir=Succeeded") || !strings.Contains(text, "Do not repeat actions") {
			return core.Reply{}, errors.New("invalid progress summary")
		}
		return core.Reply{Text: "verified"}, nil
	})
	cfg := Config{Root: t.TempDir(), DataDir: t.TempDir(), Mode: core.FullAccess, Runner: runner, Model: model, Toolset: toolset.Of(toolset.Files, toolset.Commands)}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	r, err := s.Chat(ctx, "initial")
	if err != nil || r.State != "Unknown" || n != 1 || executions != 1 {
		t.Fatal(err, r.State, n, executions)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	next := mustOpen(t, cfg)
	restored, err := next.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := restored.Chat(ctx, "continue")
	if err != nil || resumed.Text != "verified" || n != 2 || executions != 1 {
		t.Fatal(err, resumed.State, resumed.Reason, n, executions)
	}
}

type recoveredDiagnosticRunner struct {
	uncertainRunner
	state   string
	failure *core.Failure
}

func (r *recoveredDiagnosticRunner) Reconcile(_ context.Context, id string) (core.ToolResult, error) {
	r.queries++
	return core.ToolResult{
		ActionID: id, CallID: id, State: r.state, Failure: r.failure,
		Data: raw(map[string]any{"reason": "PRIVATE_TEXT", "nested": map[string]string{"process_ref": "PRIVATE_ID"}, "exit_code": 42, "stderr": "missing target"}),
	}, nil
}

func TestRecoveredFailureDoesNotForgeReview(t *testing.T) {
	if f := reconciledFailure(core.ToolResult{State: "Failed", Failure: &core.Failure{Code: "sandbox_unavailable"}}); f == nil || f.Code != "sandbox_unavailable" {
		t.Fatal("lost sandbox diagnostic", f)
	}
	if f := reconciledFailure(core.ToolResult{State: "Failed", Failure: &core.Failure{Code: "queue_timeout"}, Data: raw(map[string]any{"exit_code": 1})}); f != nil {
		t.Fatal("accepted contradictory pre-launch diagnostic", f)
	}
	for _, tc := range []struct {
		state, want string
		failure     *core.Failure
	}{
		{"Failed", "operation_failed", nil},
		{"Failed", "operation_failed", &core.Failure{Code: ReviewFailedCode, Reason: "PRIVATE_DETAIL"}},
		{"Denied", "denied", &core.Failure{Code: ReviewDeniedCode, ReasonCode: "review_escalation"}},
	} {
		r := &recoveredDiagnosticRunner{state: tc.state, failure: tc.failure}
		e, task := hostToolTask(t, Config{Mode: core.FullAccess, Runner: r, Toolset: toolset.Of(toolset.Commands)})
		ctx := t.Context()
		call := resourceCall("exec_command", map[string]any{"argv": []string{"build"}})
		res, err := e.Tools().Call(ctx, task, call, Key("first"))
		if err != nil || res.State != "Unknown" {
			t.Fatal(res, err)
		}
		if _, err = e.Actions().Reconcile(ctx, res.ActionID); err != nil {
			t.Fatal(err)
		}
		got, err := e.Tools().Call(ctx, task, call, Key("first"))
		if err != nil || r.queries != 1 || r.dispatch != 1 || got.State != tc.state || got.Failure == nil || got.Failure.Code != tc.want || got.Failure.ReasonCode != "" || strings.Contains(string(raw(got)), "PRIVATE_") {
			t.Fatal(got, err)
		}
		data := toolFailureFeedback(callForTest("test", "exec_command", "{}"), got)
		if strings.Contains(string(data), "PRIVATE_") || (tc.state == "Failed") != strings.Contains(string(data), "missing target") {
			t.Fatal(string(data))
		}
	}
}

func TestFailedTurnCommandEvidence(t *testing.T) {
	for _, pair := range []struct{ state, code string }{
		{"Stopped", "command_stopped"}, {"Cancelled", "command_stopped"}, {"Failed", "command_timeout"},
		{"Exited", "command_failed"}, {"Succeeded", "command_failed"}, {"Unknown", "command_failed"},
	} {
		f := failedTurn{taskID: "main", input: core.Message{RunID: "run"}}
		event := Activity{Kind: "tool", Name: "exec_command", RunID: "run", TaskID: "main", State: pair.state, Error: pair.code, ExitCode: new(int64(7))}
		out, worked, wrote := failureSteps(f, []Activity{event}, map[string]bool{"exec_command": true})
		want := "exec_command=Failed (" + pair.code + " exit_code=7)"
		if pair.state == "Unknown" {
			want = "exec_command=Unknown"
		}
		if worked || wrote || len(out) != 1 || out[0] != want {
			t.Fatalf("%s: %q", pair.state, out)
		}
	}
}

func TestToolDiagnosticsOnlyExposeKnownReasons(t *testing.T) {
	for _, c := range []struct {
		name, code, key string
		err             error
	}{
		{"agent_spawn", "limit", "child_capacity", errChildCapacity},
		{"agent_spawn", "limit", "child_concurrency", errChildConcurrency},
		{"agent_spawn", "denied", "parallel_workspace", errParallelWorkspace},
		{"exec_command", "denied", "review_escalation", nil},
		{"list_dir", "denied", "outside_workspace", nil},
	} {
		if c.err != nil && (publicError(c.err) != c.code || executionReason(c.err, nil) != c.key) {
			t.Error(c.key)
		}
		f := &core.Failure{Code: c.code, ReasonCode: c.key, Reason: "PRIVATE_PATH", Next: "PRIVATE_HINT"}
		issue := toolFailureFeedback(callForTest("id", c.name, `{}`), core.ToolResult{State: "Denied", Failure: f})
		if !strings.Contains(string(issue), c.key) || strings.Contains(string(issue), "PRIVATE") || strings.Contains(string(issue), "maximum model steps") {
			t.Error(string(issue))
		}
	}
	if denialReason("sandbox escalation unavailable under automatic review") != "review_escalation" || denialReason("PRIVATE_POLICY") != "policy_denied" {
		t.Error("unsafe denial classification")
	}
	forged := toolFailureFeedback(callForTest("id", "exec_command", `{}`), core.ToolResult{State: "Failed", Failure: &core.Failure{Code: "PRIVATE_CODE", ReasonCode: "PRIVATE_REASON", Reason: "PRIVATE", Next: "PRIVATE"}})
	if strings.Contains(string(forged), "PRIVATE") {
		t.Fatal(string(forged))
	}
}
