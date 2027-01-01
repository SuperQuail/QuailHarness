package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func checkToolVerdict(t *testing.T, e *Engine, task string, call core.ToolCall, want string) {
	t.Helper()
	d, err := e.Policy().Check(t.Context(), task, call)
	if err != nil || d.Verdict != want {
		t.Fatalf("%s %s: want %s, got %+v, %v", call.Tool.Name, call.Args, want, d, err)
	}
}

func TestAutomaticApprovalScheduling(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("delegate")}}
	runner := &approvalCountRunner{}
	e := mustOpen(t, Config{
		Mode: core.AutoApprove, Model: core.ModelFunc(calls.generate), Models: ModelMap{"approval-model": reviewer},
		Runner: runner, Toolset: toolset.Coordinator().With(toolset.Jobs, toolset.ResultRead, toolset.ChildReport),
	})
	bindApprovalModel(t, e)
	run, parent := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	work := calls.next(t, ctx, true)
	list := resourceCall("agent_list", map[string]any{})
	checkToolVerdict(t, e, run.TaskID, list, "deny")
	if _, err = e.Tools().Load(ctx, run.TaskID, list.Tool); err != nil {
		t.Fatal(err)
	}
	wait := func(id string) core.ToolCall {
		return resourceCall("agent_wait", map[string]any{"instance_ids": []string{id}, "timeout_ms": 10})
	}
	for _, call := range []core.ToolCall{
		wait(child.ID), list, resourceCall("job_list", map[string]any{}), resourceCall("task_list", map[string]any{}),
		resourceCall("tool_search", map[string]string{"query": "agent"}),
	} {
		checkToolVerdict(t, e, run.TaskID, call, "allow")
		if result, err := e.Tools().Call(ctx, run.TaskID, call); err != nil || result.State != "Succeeded" {
			t.Fatalf("%s: %+v %v", call.Tool.Name, result, err)
		}
	}
	checkToolVerdict(t, e, run.TaskID, wait("unrelated"), "deny")
	if result, err := e.Tools().Call(ctx, run.TaskID, wait("unrelated")); err != nil || result.State != "Denied" {
		t.Fatal(result, err)
	}
	for _, call := range []core.ToolCall{
		resourceCall("tool_search", map[string]any{"select": map[string]string{"name": list.Tool.Name, "version": list.Tool.Version}}),
		resourceCall("job_output", map[string]string{"job_id": "job"}),
		resourceCall("result_read", map[string]string{"result_id": uid()}),
		resourceCall("task_create", map[string]string{"objective": "track"}),
	} {
		checkToolVerdict(t, e, run.TaskID, call, core.VerdictReview)
	}
	reviews := bucketRows[ApprovalReview](t, e, "approval_reviews")
	if runner.count() != 0 || reviewer.count() != 1 || len(reviews) != 1 || reviews[0].Tool.Name != "agent_spawn" {
		t.Fatalf("runner=%d reviewer=%d reviews=%+v", runner.count(), reviewer.count(), reviews)
	}
	work.answer <- core.Reply{Text: "checked"}
	finishAgentRun(t, ctx, e, calls, run, parent, "checked", "Succeeded")
}

func TestAutomaticApprovalWorkspaceReads(t *testing.T) {
	for _, route := range []string{"direct", "local", "inherited read-only"} {
		t.Run(route, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			for name, data := range map[string][]byte{"main.go": []byte("package demo"), ".env": []byte("package hidden"), "pixel.png": sessionPNG(t, 1)} {
				if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := Config{Root: root, Mode: core.AutoApprove, Toolset: toolset.Editor(), ModelID: "main-model", Model: sessionVisionModel{}}
			if route == "local" {
				runner, err := local.New(local.Config{Root: root})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { runner.Close() })
				cfg.Runner = runner
			}
			e := mustOpen(t, cfg)
			s := mustCreate(t, e, SessionConfig{Scope: "test"})
			var refs []core.ToolRef
			for _, name := range cfg.Toolset.Names() {
				refs = append(refs, approvalToolRef(t, name))
			}
			_, task := approvalReviewRun(t, e, s, core.AutoApprove, "inspect", nil, refs...)
			if route == "inherited read-only" {
				if err := e.update(ctx, func(tx Transaction) error {
					row, err := get[taskRow](tx, "tasks", task)
					if err != nil {
						return err
					}
					row.Mode, row.InheritedReview = core.ReadOnly, true
					return put(tx, "tasks", task, row)
				}); err != nil {
					t.Fatal(err)
				}
				checkToolVerdict(t, e, task, writeForEffectTest(), "deny")
			}
			for _, call := range []core.ToolCall{
				resourceCall("read_file", map[string]string{"path": "main.go"}),
				resourceCall("read_image", map[string]string{"path": "pixel.png"}),
				resourceCall("grep", map[string]string{"pattern": "package"}),
				resourceCall("glob", map[string]string{"pattern": "*"}),
				resourceCall("list_dir", map[string]string{"path": "."}),
			} {
				checkToolVerdict(t, e, task, call, "allow")
				result, err := e.Tools().Call(ctx, task, call)
				got := string(result.Data)
				if err != nil || result.State != "Succeeded" || strings.Contains(got, ".env") || strings.Contains(got, "hidden") {
					t.Fatalf("%s: %+v %v", call.Tool.Name, result, err)
				}
				if call.Tool.Name != "read_image" && !strings.Contains(got, "main.go") && !strings.Contains(got, "package demo") {
					t.Fatalf("%s omitted normal file: %s", call.Tool.Name, got)
				}
			}
			checkToolVerdict(t, e, task, resourceCall("read_file", map[string]string{"path": ".env"}), core.VerdictReview)
			checkToolVerdict(t, e, task, resourceCall("grep", map[string]string{"path": ".git", "pattern": "token"}), core.VerdictReview)
			checkToolVerdict(t, e, task, resourceCall("read_file", map[string]string{"path": "../main.go"}), "deny")
			if reviews := bucketRows[ApprovalReview](t, e, "approval_reviews"); len(reviews) != 0 {
				t.Fatal(reviews)
			}
		})
	}
}

func TestAutomaticApprovalRespectsHostPolicy(t *testing.T) {
	for _, verdict := range []string{"ask", "deny"} {
		t.Run(verdict, func(t *testing.T) {
			ctx := integrationContext(t)
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0600); err != nil {
				t.Fatal(err)
			}
			e, task := hostToolTask(t, Config{Root: root, Mode: core.AutoApprove, Toolset: toolset.ReadOnly(),
				Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
					return core.Decision{Verdict: verdict}, nil
				})})
			call := resourceCall("read_file", map[string]string{"path": "a.txt"})
			checkToolVerdict(t, e, task, call, verdict)
			result, err := e.Tools().Call(ctx, task, call)
			if err != nil {
				t.Fatal(err)
			}
			if verdict == "ask" {
				if result.State != "Pending" {
					t.Fatal(result)
				}
				if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: result.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
					t.Fatal(err)
				}
				result, err = e.Tools().Result(ctx, result.CallID)
				if err != nil || result.State != "Succeeded" || !strings.Contains(string(result.Data), "hello") {
					t.Fatal(result, err)
				}
			} else if result.State != "Denied" {
				t.Fatal(result)
			}
			if reviews := bucketRows[ApprovalReview](t, e, "approval_reviews"); len(reviews) != 0 {
				t.Fatal(reviews)
			}
		})
	}
}

func TestAutomaticApprovalRechecksPreflight(t *testing.T) {
	for _, change := range []string{"policy", "instruction", "workspace", "progress"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			var e *Engine
			policy := core.AuthorizeFunc(func(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
				allow := core.Decision{Verdict: "allow"}
				if change == "policy" {
					_, err := e.Policy().Set(ctx, tc.Scope, core.AutoApprove)
					return allow, err
				}
				return allow, e.update(ctx, func(tx Transaction) error {
					task, err := get[taskRow](tx, "tasks", tc.TaskID)
					if err != nil {
						return err
					}
					task.Version++
					switch change {
					case "instruction":
						task.InstructionVersion++
					case "workspace":
						task.Workspace.ID = "new"
					}
					return put(tx, "tasks", task.ID, task)
				})
			})
			e = mustOpen(t, Config{Mode: core.AutoApprove, Policy: policy, Model: &approvalScriptModel{}, Toolset: toolset.Only("task_list")})
			s := mustCreate(t, e, SessionConfig{Scope: "test"})
			_, task := approvalReviewRun(t, e, s, core.AutoApprove, "inspect", nil, approvalToolRef(t, "task_list"))
			result, err := e.Tools().Call(ctx, task, resourceCall("task_list", map[string]any{}))
			if change == "progress" {
				if err != nil || result.State != "Succeeded" {
					t.Fatal(result, err)
				}
			} else if !errors.Is(err, core.ErrDenied) || len(bucketRows[callRow](t, e, "tool_calls")) != 0 {
				t.Fatalf("changed authorization passed preflight: %+v %v", result, err)
			}
		})
	}
}

func TestApprovalHostPolicyChangesDuringReview(t *testing.T) {
	for _, tc := range []struct {
		name, verdict string
	}{
		{"allow then deny", "deny"},
		{"allow then ask", "ask"},
		{"retry", "deny"},
		{"host approved", "deny"},
		{"reviewer asks", "ask"},
		{"model spawn", "ask"},
		{"host spawn", "deny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			ctx := t.Context()
			verdict := "allow"
			if tc.name == "host approved" {
				verdict = "ask"
			}
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
				approvalEach(func(int) (core.Reply, error) {
					verdict = tc.verdict
					switch tc.name {
					case "retry":
						return core.Reply{Text: "malformed"}, nil
					case "reviewer asks":
						return core.Reply{Text: approvalJSON("ask", "medium", "Confirm this change.")}, nil
					}
					return core.Reply{Text: approvalJSON("allow", "low", "Scoped operation.")}, nil
				}),
			}}
			runner := &approvalCountRunner{}
			e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, runner)
			bindApprovalModel(t, e)
			call := bindingTestWrite(t)
			if strings.HasSuffix(tc.name, "spawn") {
				call = resourceCall("agent_spawn", map[string]string{"task": "inspect"})
			}
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "inspect", nil, call.Tool)
			checks := 0
			e.cfg.Policy = core.AuthorizeFunc(func(ctx context.Context, observed core.ToolContext) (core.Decision, error) {
				checks++
				if observed.TaskID != taskID || observed.Mode != core.AutoApprove || observed.Call.Tool != call.Tool {
					t.Fatalf("unexpected policy context: %+v", observed)
				}
				if observed.Call.Tool.Name == "agent_spawn" {
					var in struct{ Role, Task string }
					if decode(observed.Call.Args, &in) != nil || in.Role != "default" || in.Task != "inspect" {
						t.Fatalf("missing effective role: %s", observed.Call.Args)
					}
				}
				// Host code may access the store. It never receives the live arguments.
				observed.Call.Args[0] = '!'
				_, err := e.Runs().Status(ctx, runID)
				return core.Decision{Verdict: verdict}, err
			})
			if tc.name == "host spawn" {
				approvalReviewMakeMainTask(t, e, taskID)
				if _, err := e.Agents().Spawn(ctx, taskID, SpawnOptions{Task: "inspect"}); !errors.Is(err, core.ErrDenied) {
					t.Fatal(err)
				}
			} else {
				result, err := e.Tools().Call(ctx, taskID, call)
				if err != nil {
					t.Fatal(err)
				}
				if tc.name == "host approved" || tc.name == "reviewer asks" {
					if result.State != "Pending" {
						t.Fatal(result)
					}
					if _, err := e.Approvals().Resolve(ctx, Resolution{ApprovalID: result.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
						t.Fatal(err)
					}
					grant, err := read[grantRow](ctx, e, "grants", grantKey(result.ApprovalID))
					if err != nil || grant.Used > 0 || grant.RevokedAt == nil {
						t.Fatal(grant, err)
					}
					result, err = e.Tools().Result(ctx, result.CallID)
				}
				if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Reason != "policy_changed" {
					t.Fatal(result, err)
				}
			}
			want := 2
			if tc.name == "host approved" {
				want++ // Host approval is checked before the first model request too.
			}
			audit, err := e.ApprovalReviews(ctx, runID, Page{})
			if err != nil || len(audit.Items) != 1 || audit.Items[0].StaleReason != "policy_changed" || audit.Items[0].ConsumedAt != nil {
				t.Fatal(audit, err)
			}
			if checks != want || reviewer.count() != 1 || runner.count() != 0 || len(bucketRows[childRow](t, e, "instances")) != 0 {
				t.Fatal(checks, reviewer.count(), runner.count())
			}
		})
	}
}
