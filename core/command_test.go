package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core/toolset"
)

func commandContext(args string) ToolContext {
	def, _ := BuiltinTool("exec_command")
	return ToolContext{Mode: FullAccess, CallID: "c", Call: ToolCall{Tool: def.Ref, Args: json.RawMessage(args)}}
}

func TestCommandForms(t *testing.T) {
	def, _ := BuiltinTool("exec_command")
	for _, args := range []string{cmdArgs, `{"argv":["x","a b"],"shell":"none","wait_ms":0}`, `{"command":"echo hi","shell":"bash","wait_ms":300000,"timeout_ms":300000}`, `{"command":"x","shell":"sh"}`, `{"command":"x","shell":"powershell"}`, `{"command":"x","shell":"pwsh"}`} {
		d, err := AuthorizeTool(t.Context(), commandContext(args), authorizationRunner(t), nil)
		if err != nil || d.Verdict != "allow" {
			t.Errorf("%s: %v %v", args, d, err)
		}
	}
	for _, args := range []string{`{}`, `{"argv":[" "]}`, `{"argv":["x",""]}`, `{"argv":["x","a\u0000b"]}`, `{"argv":["x"],"command":"y","shell":"sh"}`, `{"argv":["x"],"command":"y"}`, `{"argv":["x"],"shell":"pwsh"}`, `{"command":"x"}`, `{"command":"x","shell":"none"}`, `{"command":"x","shell":"cmd"}`, `{"command":" ","shell":"bash"}`, `{"command":"x\u0000","shell":"sh"}`, `{"argv":["x"],"cwd":"..\\x"}`, `{"argv":["x"],"cwd":"C:/x"}`, `{"argv":["x"],"cwd":"/x"}`, `{"argv":["x"],"cwd":""}`, `{"argv":["x"],"cwd":"x\u0000"}`, `{"argv":["x"],"wait_ms":-1}`, `{"argv":["x"],"wait_ms":300001}`, `{"argv":["x"],"wait_ms":1.0}`, `{"argv":["x"],"timeout_ms":0}`, `{"argv":["x"],"timeout_ms":300001}`, `{"argv":["x"],"tty":null}`, `{"argv":["x"],"ARGV":["other"]}`, `{"argv":["x"],"argv":["other"]}`, `{"argv":["x"],"process_ref":"p"}`} {
		if ValidateToolArgs(def, json.RawMessage(args)) == nil {
			t.Errorf("accepted %s", args)
		}
		if _, err := RunBuiltin(t.Context(), authorizationRunner(t), commandContext(args), true); err == nil {
			t.Errorf("dispatched %s", args)
		}
	}
}

func TestCommandCapabilities(t *testing.T) {
	for _, args := range []string{`{"argv":["x"],"tty":true}`, `{"argv":["x"],"background":true}`} {
		tc := commandContext(args)
		tc.AllowBackground = true
		if _, err := RunBuiltin(t.Context(), authorizationRunner(t), tc, false); !errors.Is(err, ErrUnsupported) {
			t.Fatal(err)
		}
	}
	for _, jobs := range []bool{false, true} {
		tc := commandContext(`{"argv":["x"],"wait_ms":0}`)
		tc.AllowBackground = !jobs
		tc.PublishOutput = func(string, []byte) (string, error) { return "ref", nil }
		if _, err := json.Marshal(tc); err != nil {
			t.Fatal(err)
		}
		runner := RunnerFunc(func(ctx context.Context, got ToolContext) (json.RawMessage, error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) < 25*time.Second || time.Until(deadline) > 30*time.Second || got.AllowBackground != jobs || got.PublishOutput == nil || got.CallID != "c" {
				t.Fatal(deadline, got)
			}
			return json.RawMessage(`{"state":"Running","job_id":"j","process_ref":"private"}`), nil
		})
		out, err := RunBuiltin(t.Context(), runner, tc, jobs)
		if jobs && (err != nil || !strings.Contains(string(out), "private")) || !jobs && (!errors.Is(err, ErrOutcomeUnknown) || out != nil) {
			t.Fatal(string(out), err)
		}
	}
}

func TestStandalonePrivateCommandResult(t *testing.T) {
	for _, data := range []string{
		`{"state":"Exited","exit_code":0,"metadata":[{"process_ref":"private"}]}`,
		`{"state":"Unknown"}`,
		`{"state":"Running","job_id":"j"}`,
	} {
		runner := RunnerFunc(func(context.Context, ToolContext) (json.RawMessage, error) {
			return json.RawMessage(data), nil
		})
		if out, err := RunBuiltin(t.Context(), runner, commandContext(cmdArgs), false); out != nil || !errors.Is(err, ErrOutcomeUnknown) {
			t.Fatal(string(out), err)
		}
	}
}

func TestJobInputBoundary(t *testing.T) {
	def, _ := BuiltinTool("job_input")
	if !ManagedTool("job_input") || !WriteTool("job_input") || !DefaultTool("job_input") {
		t.Fatal(def)
	}
	for _, args := range []string{`{"job_id":"j"}`, `{"job_id":"j","chars":""}`, `{"job_id":" ","chars":"x"}`, `{"job_id":"j","chars":"x","process_ref":"p"}`, `{"job_id":"j","chars":"x","command":"y"}`} {
		if ValidateToolArgs(def, json.RawMessage(args)) == nil {
			t.Fatal(args)
		}
	}
	for _, args := range []string{
		`{"job_id":"j","chars":"x","process_ref":"p","command":"y"}`,
		`{"job_id":"j","chars":"x","process_ref":"p","process_ref":"q"}`,
		`{"job_id":"j","chars":"x","process_ref":null}`,
	} {
		tc := ToolContext{Mode: FullAccess, Call: ToolCall{Tool: def.Ref, Args: json.RawMessage(args)}}
		if _, err := RunBuiltin(t.Context(), authorizationRunner(t), tc, false); !errors.Is(err, ErrInvalid) {
			t.Fatal(args, err)
		}
	}
	for _, name := range []string{"job_input", "job_stop", "job_output"} {
		args := map[string]string{"job_id": "j", "process_ref": "p"}
		if name == "job_input" {
			args["chars"] = "\n"
		}
		if name == "job_stop" {
			args["reason"] = "done"
		}
		tc := ToolContext{Mode: FullAccess, Call: ToolCall{Tool: ToolRef{Name: name}, Args: raw(args)}}
		runner := RunnerFunc(func(_ context.Context, got ToolContext) (json.RawMessage, error) {
			if string(got.Call.Args) != string(tc.Call.Args) {
				t.Fatal(got)
			}
			return json.RawMessage(`{}`), nil
		})
		if _, err := RunBuiltin(t.Context(), runner, tc, false); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCommandDeadlineReceipt(t *testing.T) {
	for _, tt := range []struct {
		out       string
		confirmed bool
	}{
		{`{"state":"Stopped","timed_out":true}`, true}, {`{"state":"Exited","exit_code":7}`, true}, {`{"state":"Exited","exit_code":0}`, true},
		{`{"state":"Unknown"}`, false}, {`{"state":"Exited"}`, false}, {`{"state":"Exited","exit_code":"0"}`, false}, {`{"state":"StopRequested"}`, false}, {`{"state":"Running","job_id":"j"}`, false}, {`{"state":"Unknown","state":"Stopped"}`, false}, {`{"state":"Stopped","State":"Unknown"}`, false}, {`{}`, false}, {`{`, false},
	} {
		runner := RunnerFunc(func(ctx context.Context, _ ToolContext) (json.RawMessage, error) {
			<-ctx.Done()
			return json.RawMessage(tt.out), nil
		})
		out, err := RunBuiltin(t.Context(), runner, commandContext(`{"argv":["x"],"timeout_ms":1}`), true)
		if tt.confirmed && (err != nil || string(out) != tt.out) || !tt.confirmed && (!errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, context.DeadlineExceeded) || out != nil) {
			t.Errorf("%s: %s %v", tt.out, out, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runner := RunnerFunc(func(context.Context, ToolContext) (json.RawMessage, error) {
		cancel()
		return json.RawMessage(`{"state":"Stopped"}`), nil
	})
	tc := commandContext(`{}`)
	tc.Call.Tool.Name = "job_stop"
	if out, err := RunBuiltin(ctx, runner, tc, false); out != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(out, err)
	}
}

type phasedCommandRunner struct {
	RunnerFunc
	managed bool
}

func (r phasedCommandRunner) ManagesCommandTimeout() bool { return r.managed }

func TestCommandTimeoutCapability(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	parent, _ := ctx.Deadline()
	cmd := commandContext(`{"argv":["tool"],"timeout_ms":1000}`)
	for _, managed := range []bool{false, true} {
		r := phasedCommandRunner{managed: managed, RunnerFunc: func(ctx context.Context, _ ToolContext) (json.RawMessage, error) {
			deadline, ok := ctx.Deadline()
			if !ok || managed && !deadline.Equal(parent) || !managed && !deadline.Before(parent) {
				t.Fatalf("managed=%v deadline=%v parent=%v", managed, deadline, parent)
			}
			return json.RawMessage(`{"state":"Exited","exit_code":0}`), nil
		}}
		if _, err := RunBuiltin(ctx, r, cmd, false); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCommandPreparationFeedback(t *testing.T) {
	r := RunnerFunc(func(context.Context, ToolContext) (json.RawMessage, error) {
		return nil, errors.Join(ErrCheckpointTimeout, context.DeadlineExceeded, errors.New("sensitive path"))
	})
	call := agentProposal("exec_command", cmdArgs).Calls[0]
	a := Agent{cfg: AgentConfig{Runner: r}}
	out, err := a.toolOutput(t.Context(), commandContext(cmdArgs), call, nil)
	if err != nil || !out.Failed || !strings.Contains(string(out.Data), `"error":"checkpoint_timeout"`) ||
		!strings.Contains(string(out.Data), `"started":false`) || strings.Contains(string(out.Data), "sensitive") {
		t.Fatalf("missing safe checkpoint feedback: %+v %v", out, err)
	}
	for _, timeout := range []error{ErrQueueTimeout, ErrCheckpointTimeout} {
		joined := errors.Join(timeout, ErrOutcomeUnknown)
		if data, err := commandResult(t.Context(), nil, joined, false); data != nil || !errors.Is(err, ErrOutcomeUnknown) {
			t.Fatalf("lost uncertain receipt: %s %v", data, err)
		}
		a.cfg.Runner = RunnerFunc(func(context.Context, ToolContext) (json.RawMessage, error) {
			return nil, joined
		})
		if out, err := a.toolOutput(t.Context(), commandContext(cmdArgs), call, nil); !errors.Is(err, ErrOutcomeUnknown) || len(out.Data) != 0 {
			t.Fatalf("unsafe retry feedback for %v: %s %v", timeout, out.Data, err)
		}
	}
}

type classifiedCommandRunner struct {
	RunnerFunc
	code string
}

func (r classifiedCommandRunner) CommandFailureCode(error) string { return r.code }

func TestStandaloneCommandLaunchFeedback(t *testing.T) {
	call := agentProposal("exec_command", cmdArgs).Calls[0]
	private := errors.New("PRIVATE host failure")
	run := RunnerFunc(func(context.Context, ToolContext) (json.RawMessage, error) { return nil, private })
	for _, code := range []string{"executable_not_found", "shell_not_found", "process_start_failed", "sandbox_access_denied", "checkpoint_failed", "sandbox_unavailable"} {
		r := classifiedCommandRunner{run, code}
		if code == "sandbox_unavailable" {
			r.RunnerFunc = func(context.Context, ToolContext) (json.RawMessage, error) {
				return nil, errors.Join(ErrSandboxUnavailable, private)
			}
		}
		a := Agent{cfg: AgentConfig{Runner: r}}
		out, err := a.toolOutput(t.Context(), commandContext(cmdArgs), call, nil)
		var feedback map[string]any
		if err != nil || !out.Failed || out.CallID != call.CallID || json.Unmarshal(out.Data, &feedback) != nil ||
			feedback["error"] != code || feedback["started"] != false || feedback["phase"] == nil ||
			feedback["reason"] == nil || feedback["next"] == nil || feedback["retry"] == nil || strings.Contains(string(out.Data), "PRIVATE") {
			t.Fatalf("%s: %s %v", code, out.Data, err)
		}
	}
	for _, runner := range []Runner{run, classifiedCommandRunner{run, "PRIVATE"}, classifiedCommandRunner{run, ""}} {
		a := Agent{cfg: AgentConfig{Runner: runner}}
		if out, err := a.toolOutput(t.Context(), commandContext(cmdArgs), call, nil); !errors.Is(err, private) || len(out.Data) != 0 {
			t.Fatalf("unclassified host error transformed into a receipt: %s %v", out.Data, err)
		}
	}
}

func TestCommandTimedOutValidation(t *testing.T) {
	for _, data := range []string{
		`{"state":"Exited","exit_code":0,"TIMED_OUT":true}`,
		`{"state":"Exited","exit_code":0,"timed_out":true,"Timed_Out":false}`,
		`{"state":"Exited","exit_code":0,"timed_out":null}`,
		`{"state":"Exited","exit_code":0,"timed_out":"false"}`,
	} {
		if out, err := commandResult(t.Context(), json.RawMessage(data), nil, true); !errors.Is(err, ErrInvalid) || out != nil {
			t.Errorf("accepted malformed timeout: %s %v", out, err)
		}
	}
}

func TestStandaloneCommandCheckpoint(t *testing.T) {
	for _, tt := range []struct {
		out    string
		err    error
		failed bool
	}{
		{`{"state":"Exited","exit_code":0,"timed_out":true}`, nil, true},
		{`{"state":"Exited","exit_code":0,"timed_out":false}`, nil, false},
		{`{"state":"Stopped"}`, nil, true}, {`{"state":"Exited","exit_code":1}`, nil, true}, {`{"state":"Exited","exit_code":0}`, nil, false}, {`{"state":"Stopped"}`, ErrOutcomeUnknown, false}, {`{"state":"Unknown"}`, nil, false},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		runner := RunnerFunc(func(_ context.Context, tc ToolContext) (json.RawMessage, error) {
			calls++
			if tc.CallID != "a" || tc.AllowBackground {
				t.Fatal(tc)
			}
			cancel()
			return json.RawMessage(tt.out), tt.err
		})
		model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
			for _, def := range req.Tools {
				for _, key := range []string{"patch_ref", "background", "tty", "wait_ms"} {
					if strings.Contains(string(def.Schema), `"`+key+`"`) {
						t.Fatal(key)
					}
				}
			}
			if len(req.Messages) == 1 {
				return agentProposal("exec_command", cmdArgs), nil
			}
			return Reply{Text: "done"}, nil
		})
		a, err := NewAgent(AgentConfig{Mode: FullAccess, Model: model, Runner: runner, Toolset: toolset.Only("exec_command", "apply_patch")})
		if err != nil {
			t.Fatal(err)
		}
		cp, err := BeginTurn(History{}, Message{Text: "test"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.Resume(ctx, cp, func(saved Checkpoint) error { cp = saved; return nil })
		if tt.err != nil || strings.Contains(tt.out, "Unknown") {
			if !errors.Is(err, ErrOutcomeUnknown) || !cp.InFlight || len(cp.Outputs) != 0 {
				t.Fatal(err, cp)
			}
			if _, err = a.Resume(t.Context(), cp, nil); !errors.Is(err, ErrUnknown) {
				t.Fatal(err)
			}
		} else {
			if !errors.Is(err, context.Canceled) || cp.InFlight || len(cp.Outputs) != 1 || cp.Outputs[0].Failed != tt.failed || string(cp.Outputs[0].Data) != tt.out {
				t.Fatal(err, cp)
			}
			if _, err = a.Resume(t.Context(), cp, nil); err != nil {
				t.Fatal(err)
			}
		}
		if calls != 1 {
			t.Fatal(calls)
		}
	}
}
