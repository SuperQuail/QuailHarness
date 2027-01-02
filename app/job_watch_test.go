package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	reviewpkg "github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type watchedStub struct {
	core.RunnerFunc
	done chan json.RawMessage
}

func (r watchedStub) WaitJob(ctx context.Context, id, ref string) (json.RawMessage, error) {
	if id != "build" || ref != "private-generation" {
		return nil, core.ErrConflict
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case data := <-r.done:
		return data, nil
	}
}

func TestAppManagedJob(t *testing.T) {
	for _, kind := range []string{"tty", "background", "wait_ms", "fast"} {
		t.Run(kind, func(t *testing.T) {
			ctx := integrationContext(t)
			var publish func(string, []byte) (string, error)
			calls := 0
			runner := watchedStub{done: make(chan json.RawMessage, 1), RunnerFunc: func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
				calls++
				if tc.CallID == "" || tc.ActionID != tc.CallID {
					t.Fatal("missing dispatch identity")
				}
				state := "Running"
				data := map[string]any{"job_id": "build", "process_ref": "private-generation", "details": []any{map[string]any{"PROCESS_REF": "private-generation"}}}
				if tc.Call.Tool.Name == "exec_command" {
					if !tc.AllowBackground || tc.PublishOutput == nil {
						t.Fatal("missing launch capabilities")
					}
					publish = tc.PublishOutput
					if kind == "fast" {
						state = "Exited"
						data["exit_code"] = 17
					}
				} else {
					args, _ := decodeObject(tc.Call.Args)
					if args["process_ref"] != "private-generation" || args["job_id"] != "build" {
						t.Fatal(args)
					}
					if tc.Call.Tool.Name == "job_stop" {
						state = "StopRequested"
					}
				}
				data["state"] = state
				return raw(data), nil
			}}
			e, task := hostToolTask(t, Config{Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
			invoke := func(id, name string, args any, want string) core.ToolResult {
				t.Helper()
				res, err := e.Tools().Call(ctx, id, resourceCall(name, args))
				if err != nil || res.State != want || bytes.Contains(raw(res), []byte("private-generation")) {
					t.Fatalf("%s: %+v %s %v", name, res, res.Data, err)
				}
				return res
			}
			args := map[string]any{"command": "echo 'a b'", "shell": "sh"}
			switch kind {
			case "tty", "background":
				args[kind] = true
			default:
				args["wait_ms"] = 0
			}
			launch := invoke(task, "exec_command", args, "Succeeded")
			if !strings.Contains(string(launch.Data), "build") {
				t.Fatal(string(launch.Data))
			}
			ref, err := publish("stdout.txt", []byte("raw\x00output\n"))
			if err != nil {
				t.Fatal(err)
			}
			b, err := e.Artifacts().Read(ctx, ref)
			if err != nil || string(b) != "raw\x00output\n" {
				t.Fatal(string(b), err)
			}
			c, err := read[callRow](ctx, e, "tool_calls", launch.CallID)
			if err != nil {
				t.Fatal(err)
			}
			input := map[string]any{"job_id": "build", "chars": "yes\n"}
			other := hostTaskInScope(t, e, "one")
			invoke(other, "job_input", input, "Denied")
			if kind == "tty" {
				invoke(task, "job_input", input, "Succeeded")
			} else {
				invoke(task, "job_input", input, "Denied")
			}
			if calls != 1 && kind != "tty" || calls != 2 && kind == "tty" {
				t.Fatal(calls)
			}
			stop := map[string]any{"job_id": "build", "reason": "done"}
			invoke(task, "job_stop", stop, "Succeeded")
			invoke(task, "job_input", input, "Denied")
			if kind != "fast" {
				out := invoke(task, "job_output", map[string]any{"job_id": "build"}, "Succeeded")
				if !strings.Contains(string(out.Data), "StopRequested") {
					t.Fatal(string(out.Data))
				}
				runner.done <- raw(map[string]any{"job_id": "build", "process_ref": "private-generation", "state": "Stopped", "exit_code": 17, "output_ref": ref})
			}
			job, err := waitUntil(ctx, e, func() (jobRow, bool, error) {
				j, err := read[jobRow](ctx, e, "jobs", "build")
				return j, jobFinished(j.State), err
			})
			if err != nil || number(job.ExitCode) != 17 {
				t.Fatal(job, err)
			}
			invoke(task, "job_stop", stop, "Succeeded")
			out := invoke(task, "job_output", map[string]any{"job_id": "build"}, "Succeeded")
			if !strings.Contains(string(out.Data), job.State) || !strings.Contains(string(out.Data), `"exit_code":17`) {
				t.Fatal(string(out.Data))
			}
			owner, err := read[taskRow](ctx, e, "tasks", task)
			if err != nil || len(owner.Inbox) != 1 {
				t.Fatal(owner.Inbox, err)
			}
			msg := owner.Inbox[0]
			if _, user := reviewpkg.InboxText(msg); user || msg.ID == "" || msg.RunID != c.RunID || !strings.Contains(msg.Text, "job.finished") || strings.Contains(msg.Text, "private-generation") || strings.Contains(msg.Text, ref) {
				t.Fatal(msg)
			}
			def, _ := core.BuiltinTool("job_list")
			snap, err := e.approvalSnapshotNow(ctx, owner, resourceCall("job_list", map[string]any{}), def)
			if err != nil || bytes.Contains(snap.Evidence, []byte("job.finished")) {
				t.Fatal(string(snap.Evidence), err)
			}
			events := bucketRows[Event](t, e, "events:"+c.RunID)
			n := 0
			for _, ev := range events {
				if ev.Kind == "job.finished" {
					n++
					if !ev.Persistent || ev.TaskID != task || bytes.Contains(ev.Data, []byte("private-generation")) || !bytes.Contains(ev.Data, []byte(`"exit_code":17`)) {
						t.Fatal(ev, string(ev.Data))
					}
				}
			}
			if n != 1 {
				t.Fatal(n, events)
			}
		})
	}
}

func TestAppCommandPermissions(t *testing.T) {
	for _, mode := range []core.AccessMode{core.ReadOnly, core.WorkspaceWrite, core.FullAccess} {
		runner := &approvalCountRunner{}
		e, task := hostToolTask(t, Config{Runner: runner, Mode: mode, Policy: core.AuthorizeFunc(permitForTest), Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
		defs, err := e.Tools().List(t.Context(), task)
		if err != nil {
			t.Fatal(err)
		}
		visible := map[string]bool{}
		for _, d := range defs {
			visible[d.Ref.Name] = true
		}
		if visible["job_input"] != (mode == core.FullAccess) || visible["exec_command"] != visible["job_input"] {
			t.Fatal(mode, visible)
		}
		if mode != core.FullAccess {
			res, err := e.Tools().Call(t.Context(), task, resourceCall("job_input", map[string]string{"job_id": "x", "chars": "id\n"}))
			if err != nil || res.State != "Denied" || runner.count() != 0 {
				t.Fatal(res, err)
			}
		}
	}
	for _, missing := range []string{"job_output", "job_list", "job_stop", "job_input"} {
		runner := &approvalCountRunner{}
		e, task := hostToolTask(t, Config{Runner: runner, Mode: core.FullAccess, Toolset: toolset.Of(toolset.Commands, toolset.Jobs).Without(missing)})
		defs, err := e.Tools().List(t.Context(), task)
		if err != nil {
			t.Fatal(err)
		}
		for _, def := range defs {
			if def.Ref.Name != "exec_command" {
				continue
			}
			for _, prop := range []string{"tty", "background", "wait_ms"} {
				if missing == "job_input" && prop != "tty" {
					continue
				}
				if bytes.Contains(def.Schema, raw(prop)) {
					t.Fatal(missing, prop)
				}
				args := map[string]any{"argv": []string{"go", "test"}, prop: true}
				if prop == "wait_ms" {
					args[prop] = 0
				}
				res, err := e.Tools().Call(t.Context(), task, resourceCall("exec_command", args))
				if err == nil && res.State != "Denied" || runner.count() != 0 {
					t.Fatal(missing, res, err)
				}
			}
		}
	}
}

func TestAppPatchArtifactWithRunner(t *testing.T) {
	ctx := t.Context()
	calls := 0
	runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		calls++
		a, _ := decodeObject(tc.Call.Args)
		if a["patch"] != "real patch\n" || a["patch_ref"] != nil || string(raw(a["baselines"])) != `{"file":"v1"}` || tc.Call.Baseline != "original" {
			t.Fatal(a, tc.Call)
		}
		return raw("ok"), nil
	})
	e, task := hostToolTask(t, Config{Runner: runner, Mode: core.WorkspaceWrite, Toolset: toolset.Only("apply_patch")})
	other := hostTaskInScope(t, e, "two")
	art, err := e.Publish(ctx, task, "change.patch", []byte("real patch\n"))
	if err != nil {
		t.Fatal(err)
	}
	call := resourceCall("apply_patch", map[string]any{"patch_ref": art.Ref, "baselines": map[string]string{"file": "v1"}})
	call.Baseline = "original"
	res, err := e.Tools().Call(ctx, other, call)
	if err != nil || res.State != "Denied" || calls != 0 {
		t.Fatal(res, err)
	}
	res, err = e.Tools().Call(ctx, task, call)
	if err != nil || res.State != "Succeeded" || calls != 1 {
		t.Fatal(res, err)
	}
}

func TestAppCommandUnknown(t *testing.T) {
	calls := 0
	runner := core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
		calls++
		return nil, errors.Join(core.ErrDenied, core.ErrOutcomeUnknown)
	})
	e, task := hostToolTask(t, Config{Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands)})
	for range 2 {
		res, err := e.Tools().Call(t.Context(), task, resourceCall("exec_command", map[string]any{"argv": []string{"go", "test"}}), Key("frozen"))
		if err != nil || res.State != "Unknown" || calls != 1 {
			t.Fatal(res, calls, err)
		}
	}
}

type reconcileCommandStub struct {
	core.RunnerFunc
	state string
}

func (r reconcileCommandStub) Reconcile(_ context.Context, id string) (core.ToolResult, error) {
	return core.ToolResult{CallID: id, ActionID: id, State: r.state, Failure: &core.Failure{Code: "local", Reason: "private-generation"}, Data: json.RawMessage(`{"process_ref":"private-generation","nested":[{"PROCESS_REF":"private-generation"}],"stdout":"retained","exit_code":42}`)}, nil
}

func TestAppCommandReconcilePrivacy(t *testing.T) {
	for _, state := range []string{"Failed", "Cancelled"} {
		t.Run(state, func(t *testing.T) {
			runner := reconcileCommandStub{state: state, RunnerFunc: func(context.Context, core.ToolContext) (json.RawMessage, error) { return nil, core.ErrOutcomeUnknown }}
			e, task := hostToolTask(t, Config{Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands)})
			res, err := e.Tools().Call(t.Context(), task, resourceCall("exec_command", map[string]any{"argv": []string{"build"}}))
			if err != nil || res.State != "Unknown" {
				t.Fatal(res, err)
			}
			if _, err = e.Actions().Reconcile(t.Context(), res.ActionID); err != nil {
				t.Fatal(err)
			}
			got, err := e.Tools().Result(t.Context(), res.CallID)
			if err != nil || got.State != state || bytes.Contains(raw(got), []byte("private-generation")) || !bytes.Contains(got.Data, []byte("retained")) || !bytes.Contains(got.Data, []byte(`"exit_code":42`)) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestAppStoppedBeforePromotion(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		cancel()
		ref, err := tc.PublishOutput("stderr.txt", []byte("cancelled output"))
		if err != nil {
			return nil, err
		}
		return raw(map[string]any{"state": "Stopped", "exit_code": 137, "output_ref": ref, "process_ref": "private-generation"}), nil
	})
	e, task := hostToolTask(t, Config{Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
	res, err := e.Tools().Call(ctx, task, resourceCall("exec_command", map[string]any{"argv": []string{"build"}, "tty": true}))
	var reply jobReply
	if err != nil || res.State != "Succeeded" || decode(res.Data, &reply) != nil || reply.State != "Stopped" || number(reply.Exit) != 137 || reply.Process != "" || len(bucketRows[jobRow](t, e, "jobs")) != 0 {
		t.Fatal(res, string(res.Data), err)
	}
	data, err := e.Artifacts().Read(t.Context(), reply.OutputRef)
	if err != nil || string(data) != "cancelled output" {
		t.Fatal(string(data), err)
	}
}

func TestAppCommandFeedback(t *testing.T) {
	for _, state := range []string{"Exited", "Stopped"} {
		t.Run(state, func(t *testing.T) {
			runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
				if tc.AllowBackground {
					t.Error("foreground-only task permitted promotion")
				}
				return raw(map[string]any{"state": state, "exit_code": 23, "stdout": "test failed"}), nil
			})
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				last := req.Messages[len(req.Messages)-1]
				if last.Role != "tool" {
					return core.Reply{Calls: []core.ProposedCall{callForTest("cmd", "exec_command", `{"argv":["go","test"]}`)}}, nil
				}
				if len(last.Parts) != 1 || !last.Parts[0].Failed || !strings.Contains(last.Text, `"exit_code":23`) || !strings.Contains(last.Text, "test failed") {
					t.Errorf("feedback %+v", last)
				}
				return core.Reply{Text: "verified"}, nil
			})
			e := mustOpen(t, Config{Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands), Model: model})
			result, err := mustCreate(t, e, SessionConfig{}).Chat(integrationContext(t), "test")
			calls := bucketRows[callRow](t, e, "tool_calls")
			if err != nil || result.Text != "verified" || len(calls) != 1 || calls[0].Result.State != "Succeeded" {
				t.Fatal(result, calls, err)
			}
		})
	}
}

func TestAppJobNotificationAfterToolPair(t *testing.T) {
	runner := watchedStub{RunnerFunc: func(context.Context, core.ToolContext) (json.RawMessage, error) {
		return json.RawMessage(`{"job_id":"build","process_ref":"private-generation","state":"Exited","exit_code":4,"stdout":"untrusted text"}`), nil
	}}
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		n := len(req.Messages)
		last := req.Messages[n-1]
		if last.Text == "launch" {
			return core.Reply{Calls: []core.ProposedCall{callForTest("cmd", "exec_command", `{"argv":["build"],"background":true}`)}}, nil
		}
		if n < 4 || req.Messages[n-3].Role != "assistant" || req.Messages[n-2].Role != "tool" || !strings.Contains(last.Text, "job.finished") || !strings.Contains(last.Text, `"exit_code":4`) || strings.Contains(last.Text, "untrusted text") || strings.Contains(last.Text, "private-generation") {
			t.Errorf("unexpected messages %+v", req.Messages)
		}
		return core.Reply{Text: "received"}, nil
	})
	e := mustOpen(t, Config{Mode: core.FullAccess, Runner: runner, Model: model, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
	result, err := mustCreate(t, e, SessionConfig{}).Chat(integrationContext(t), "launch")
	if err != nil || result.Text != "received" {
		t.Fatal(result, err)
	}
	for _, f := range bucketRows[executionFrame](t, e, "frames") {
		if len(f.UserInputs) != 0 {
			t.Fatal(f.UserInputs)
		}
	}
}

func TestAppJobAcrossTurns(t *testing.T) {
	ctx := integrationContext(t)
	runner := watchedStub{done: make(chan json.RawMessage, 1), RunnerFunc: func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		if tc.Call.Tool.Name != "exec_command" {
			t.Error("unexpected dispatch", tc.Call.Tool)
		}
		return json.RawMessage(`{"job_id":"build","process_ref":"private-generation","state":"Running"}`), nil
	}}
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "tool" {
			return core.Reply{Text: last.Text}, nil
		}
		if last.Text == "status" {
			return core.Reply{Calls: []core.ProposedCall{callForTest("list", "job_list", "{}")}}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{callForTest("launch", "exec_command", `{"argv":["go","test"],"wait_ms":0}`)}}, nil
	})
	cfg := Config{DataDir: t.TempDir(), Mode: core.FullAccess, Runner: runner, Model: model, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "project"})
	first, err := s.Chat(ctx, "start")
	if err != nil || !strings.Contains(first.Text, "Running") {
		t.Fatal(first, err)
	}
	before, err := e.Runs().Status(ctx, first.RunID)
	if err != nil {
		t.Fatal(err)
	}
	peer := mustOpen(t, cfg)
	if j := bucketRows[jobRow](t, peer, "jobs")[0]; j.State != "Running" {
		t.Fatal(j)
	}
	runner.done <- json.RawMessage(`{"job_id":"build","process_ref":"private-generation","state":"Exited","exit_code":9}`)
	_, err = waitUntil(ctx, e, func() (Run, bool, error) {
		r, err := e.Runs().Status(ctx, first.RunID)
		return r, r.Cursor > before.Cursor, err
	})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := e.Events().Subscribe(ctx, first.RunID, before.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	ev, err := sub.Next(ctx)
	if err != nil || ev.Kind != "job.finished" || strings.Contains(string(ev.Data), "private-generation") {
		t.Fatal(ev, err)
	}
	owner, err := read[taskRow](ctx, e, "tasks", before.TaskID)
	if err != nil || !terminal(owner.State) || len(owner.Inbox) != 0 {
		t.Fatal(owner.State, owner.Inbox, err)
	}
	next, err := s.Chat(ctx, "status")
	if err != nil || !strings.Contains(next.Text, `"exit_code":9`) || strings.Contains(next.Text, "private-generation") {
		t.Fatal(next, err)
	}
}

func TestAppTTYReviewAndModeChange(t *testing.T) {
	fastApprovalReview(t)
	for _, mode := range []core.AccessMode{core.FullAccess, core.AutoApprove} {
		t.Run(string(mode), func(t *testing.T) {
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
			calls := 0
			runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
				calls++
				if tc.Call.Tool.Name == "job_input" && (tc.Mode != core.AutoApprove || !bytes.Contains(tc.Call.Args, []byte("private-generation"))) {
					t.Fatal(tc)
				}
				return json.RawMessage(`{"job_id":"build","process_ref":"private-generation","state":"Running"}`), nil
			})
			e := mustOpen(t, Config{Mode: core.FullAccess, Runner: runner, ModelID: "main-model", Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{}, nil }), Models: ModelResolverFunc(func(context.Context, string) (core.LanguageModel, error) { return reviewer, nil }), Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
			bindApprovalModel(t, e)
			s := mustCreate(t, e, SessionConfig{Scope: "one"})
			var refs []core.ToolRef
			for _, name := range e.cfg.Toolset.Names() {
				refs = append(refs, approvalToolRef(t, name))
			}
			_, task := approvalReviewRun(t, e, s, mode, "interactive command", nil, refs...)
			cmd := resourceCall("exec_command", map[string]any{"tty": true, "argv": []string{"sh", "-i"}})
			res, err := e.Tools().Call(t.Context(), task, cmd)
			if err != nil || res.State != "Succeeded" {
				t.Fatal(res, err)
			}
			if _, err = e.Policy().Set(t.Context(), "one", core.AutoApprove); err != nil {
				t.Fatal(err)
			}
			input := resourceCall("job_input", map[string]string{"job_id": "build", "chars": "echo 'x y'\n"})
			res, err = e.Tools().Call(t.Context(), task, input)
			if err != nil {
				t.Fatal(err)
			}
			if mode == core.FullAccess {
				if calls != 1 || res.State != "Denied" {
					t.Fatal(res, calls)
				}
				return
			}
			if res.State != "Succeeded" || calls != 2 || reviewer.count() != 2 {
				t.Fatal(res, calls, reviewer.count())
			}
			for i, op := range []core.ToolCall{cmd, input} {
				var ev reviewpkg.Evidence
				msg := reviewer.request(i).Messages[0].Text
				if decode([]byte(msg), &ev) != nil || !bytes.Equal(ev.Args, op.Args) || ev.Tool.SchemaTruncated || strings.Contains(msg, "private-generation") {
					t.Fatal(msg)
				}
			}
		})
	}
}

func TestAppJobRestart(t *testing.T) {
	runner := watchedStub{done: make(chan json.RawMessage), RunnerFunc: func(context.Context, core.ToolContext) (json.RawMessage, error) {
		return json.RawMessage(`{"job_id":"build","process_ref":"private-generation","state":"Running"}`), nil
	}}
	e, task := hostToolTask(t, Config{Mode: core.FullAccess, Runner: runner, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
	result, err := e.Tools().Call(t.Context(), task, resourceCall("exec_command", map[string]any{"argv": []string{"build"}, "background": true}))
	if err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := mustOpen(t, e.cfg)
	if j := bucketRows[jobRow](t, reopened, "jobs")[0]; j.State != "Unknown" {
		t.Fatal(j)
	}
}

func TestAppCommandReview(t *testing.T) {
	fastApprovalReview(t)
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("ok")}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, reviewer, runner)
	bindApprovalModel(t, e)
	_, task := approvalReviewRun(t, e, s, core.AutoApprove, "inspect", nil, approvalToolRef(t, "exec_command"))
	call := resourceCall("exec_command", map[string]any{"command": "printf '%s' 'x y'", "shell": "bash", "cwd": "sub", "timeout_ms": 1200})
	res, err := e.Tools().Call(t.Context(), task, call)
	if err != nil || res.State != "Succeeded" || reviewer.count() != 1 || runner.count() != 1 {
		t.Fatal(res, err)
	}
	var ev reviewpkg.Evidence
	err = decode([]byte(reviewer.request(0).Messages[0].Text), &ev)
	defs, listErr := e.Tools().List(t.Context(), task)
	if err != nil || listErr != nil || len(defs) != 1 || !bytes.Equal(ev.Tool.Schema, defs[0].Schema) || !bytes.Equal(ev.Args, call.Args) {
		t.Fatal(err, listErr, string(ev.Args), string(ev.Tool.Schema))
	}
	for _, op := range []core.ToolCall{call, resourceCall("job_input", map[string]string{"job_id": "job", "chars": "yes\n"})} {
		ap := makeApproval(taskRow{}, callRow{Call: op}, core.Decision{})
		if ap.Command != string(op.Args) {
			t.Fatal(ap.Command)
		}
	}
}
