package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

type lostTerminal struct {
	generation                   string
	starts, inputs, stops, waits int
	lost                         string
	exited                       bool
	receipt                      core.ToolResult
	queries                      []string
}

func (*lostTerminal) Root() string                                               { return "/srv/probe" }
func (*lostTerminal) Identity() string                                           { return "probe-linux" }
func (*lostTerminal) RepositoryID() string                                       { return "" }
func (r *lostTerminal) Generation() string                                       { return r.generation }
func (*lostTerminal) Close() error                                               { return nil }
func (*lostTerminal) Reconnect(context.Context) error                            { return nil }
func (*lostTerminal) ValidateWorkspace(context.Context, core.WorkspaceRef) error { return nil }
func (r *lostTerminal) WorkspaceRoot(context.Context, core.WorkspaceRef) (string, error) {
	return r.Root(), nil
}
func (*lostTerminal) CheckWorkspaceCommand(context.Context, core.ToolContext) (core.Decision, error) {
	return core.Decision{Verdict: "allow"}, nil
}
func (r *lostTerminal) Run(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if tc.ActionID == "" || tc.ActionID != tc.CallID || tc.Root != r.Root() || tc.Mode != core.WorkspaceWrite || tc.WorkspaceEscalated {
		return nil, core.ErrDenied
	}
	var args object
	if err := json.Unmarshal(tc.Call.Args, &args); err != nil {
		return nil, err
	}
	if tc.Call.Tool.Name != "exec_command" && (args["process_ref"] != "hidden-ref" || args["job_id"] != "j1") {
		return nil, core.ErrDenied
	}
	v := json.RawMessage(`{"job_id":"j1","process_ref":"hidden-ref","state":"Running","output":"hello","cursor":5}`)
	switch tc.Call.Tool.Name {
	case "exec_command":
		if args["shell"] != "sh" || args["tty"] != true {
			return nil, core.ErrDenied
		}
		r.starts++
	case "job_input":
		r.inputs++
	case "job_stop":
		r.stops++
		v = json.RawMessage(`{"job_id":"j1","process_ref":"hidden-ref","state":"StopRequested"}`)
	case "job_output":
		if args["cursor"] != float64(5) {
			return nil, core.ErrInvalid
		}
	default:
		return nil, core.ErrUnsupported
	}
	if r.lost == tc.Call.Tool.Name {
		r.receipt = core.ToolResult{ActionID: tc.ActionID, CallID: tc.CallID, State: "Succeeded", Data: v}
		return nil, core.ErrOutcomeUnknown
	}
	return v, nil
}
func (r *lostTerminal) Reconcile(ctx context.Context, id string) (core.ToolResult, error) {
	r.queries = append(r.queries, id)
	if id != r.receipt.ActionID {
		return core.ToolResult{}, core.ErrOutcomeUnknown
	}
	return r.receipt, nil
}
func (r *lostTerminal) WaitJob(ctx context.Context, id, ref string) (json.RawMessage, error) {
	r.waits++
	if id != "j1" || ref != "hidden-ref" {
		return nil, core.ErrConflict
	}
	if !r.exited {
		return nil, context.DeadlineExceeded
	}
	return json.RawMessage(`{"job_id":"j1","process_ref":"hidden-ref","state":"Exited","exit_code":7}`), nil
}
func TestRemoteStopRequiresExit(t *testing.T) {
	ctx := t.Context()
	r := &lostTerminal{generation: "same"}
	e, err := app.Open(ctx, app.Config{Root: r.Root(), Runner: r, Mode: core.WorkspaceWrite, RemoteWorkspaceID: "w", RemoteWorkspaceVersion: 1, DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	q := app.RemoteTerminalRequest{WorkspaceID: "w", Key: "launch", Action: "start", Text: "private-command"}
	for range 2 {
		v, er := e.RemoteTerminal(ctx, q)
		if er != nil || v.JobID != "j1" {
			t.Fatal(v, er)
		}
	}
	q.Text = "different"
	if _, er := e.RemoteTerminal(ctx, q); !errors.Is(er, core.ErrConflict) {
		t.Fatal("same key different intent", er)
	}
	if er := e.StopRemote(ctx); !errors.Is(er, core.ErrOutcomeUnknown) {
		t.Fatal("timeout confirmed stop", er)
	}
	ops, er := e.RemoteOperations(ctx)
	if er != nil {
		t.Fatal(er)
	}
	b, _ := json.Marshal(ops)
	if strings.Contains(string(b), "hidden-ref") || strings.Contains(string(b), "private-command") || strings.Contains(string(b), "Succeeded") || strings.Contains(string(b), "Stopped") {
		t.Fatal("stop reported as complete or private data exposed", string(b))
	}
	if got, err := e.RemoteTerminal(ctx, app.RemoteTerminalRequest{WorkspaceID: "w", Action: "output", JobID: "j1"}); err != nil || got.Output != "hello" || got.State != "Unknown" {
		t.Fatal("lost pending output", got, err)
	}
	r.exited = true
	if er = e.ReconcileRemote(ctx); er != nil {
		t.Fatal(er)
	}
	ops, er = e.RemoteOperations(ctx)
	if er != nil || len(ops) != 2 || r.starts != 1 || r.stops != 1 || r.waits != 2 || len(r.queries) != 0 {
		t.Fatal(ops, er, r)
	}
	for _, op := range ops {
		if op.State != "Exited" || op.ExitCode == nil || *op.ExitCode != 7 {
			t.Fatal(op)
		}
	}
}

func TestRemoteTerminalLostReceipt(t *testing.T) {
	for _, name := range []string{"exec_command", "job_input", "job_stop"} {
		t.Run(name, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			r := &lostTerminal{generation: "v1", lost: name}
			const id = "probe-workspace"
			open := func() *app.Engine {
				e, err := app.Open(ctx, app.Config{DataDir: dir, Mode: core.WorkspaceWrite, RemoteWorkspaceID: id, RemoteWorkspaceVersion: 1, Root: r.Root(), Runner: r})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = e.Close() })
				return e
			}
			e := open()
			var err error
			invoke := func(action, key, text string) error {
				q := request{Op: "terminal", Action: action, Key: key, Text: text, WorkspaceID: id}
				if action != "start" {
					q.JobID = "j1"
				}
				out, er := remoteTerminal(ctx, e, q)
				b, _ := json.Marshal(out)
				if strings.Contains(string(b), "hidden-ref") || strings.Contains(string(b), "process_ref") {
					t.Fatal("private reference exposed")
				}
				return er
			}
			action, text := "start", "command"
			if name != "exec_command" {
				if err = invoke(action, "launch", text); err != nil {
					t.Fatal(err)
				}
				action, text = "input", "private-keys\n"
			}
			if name == "job_stop" {
				action, text = "stop", ""
			}
			for range 2 {
				if err = invoke(action, "repeat-key", text); !errors.Is(err, core.ErrOutcomeUnknown) {
					t.Fatalf("unconfirmed %s: %v", action, err)
				}
			}
			if r.starts != 1 || r.inputs > 1 || r.stops > 1 {
				t.Fatalf("replayed before reconcile: starts=%d inputs=%d stops=%d", r.starts, r.inputs, r.stops)
			}
			// Simulate a crash without invoking the manager’s graceful StopRemote.
			if err = e.Close(); err != nil {
				t.Fatal(err)
			}
			r.generation = "v2"
			e = open()
			if err = e.ReconcileRemote(ctx); !errors.Is(err, core.ErrOutcomeUnknown) || r.waits == 0 {
				t.Fatalf("timeout treated as stopped: waits=%d err=%v", r.waits, err)
			}
			if err = invoke("input", "late", "late"); err == nil {
				t.Fatal("stale input accepted")
			}
			if err = e.StopRemote(ctx); !errors.Is(err, core.ErrOutcomeUnknown) {
				t.Fatal("unverified stop", err)
			}
			r.exited = true
			if err = e.ReconcileRemote(ctx); err != nil {
				t.Fatal(err)
			}
			if p, er := e.RemotePending(ctx); p || er != nil {
				t.Fatal(p, er)
			}
			if err = invoke("input", "late2", "late"); err == nil {
				t.Fatal("exited job accepted input")
			}
			if len(r.queries) != 1 || r.queries[0] != r.receipt.ActionID || r.starts != 1 || r.inputs != map[bool]int{true: 1}[name == "job_input"] || r.stops != map[bool]int{true: 1}[name == "job_stop"] {
				t.Fatalf("starts=%d inputs=%d stops=%d queries=%v", r.starts, r.inputs, r.stops, r.queries)
			}
			t.Logf("starts=%d inputs=%d stops=%d queries=%d waits=%d", r.starts, r.inputs, r.stops, len(r.queries), r.waits)
		})
	}
}
