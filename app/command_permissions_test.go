package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type workspaceTestRunner struct {
	verdict string
	runs    []core.ToolContext
	probe   func(core.ToolContext)
	failure error
}

func (r *workspaceTestRunner) CheckWorkspaceCommand(_ context.Context, tc core.ToolContext) (core.Decision, error) {
	if tc.WorkspaceEscalated {
		return core.Decision{}, core.ErrDenied
	}
	if r.probe != nil {
		r.probe(tc)
	}
	return core.Decision{Verdict: r.verdict, Reason: "external target"}, nil
}
func (r *workspaceTestRunner) Run(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
	r.runs = append(r.runs, tc)
	var in jobRequest
	_ = decode(tc.Call.Args, &in)
	if in.TTY || tc.Call.Tool.Name == "job_input" {
		return json.RawMessage(`{"state":"Running","job_id":"interactive","process_ref":"generation"}`), nil
	}
	return json.RawMessage(`{"state":"Exited","exit_code":0}`), r.failure
}
func workspaceTestConfig(r *workspaceTestRunner) Config {
	return Config{Mode: core.WorkspaceWrite, Runner: r, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)}
}
func TestWorkspaceCommandApproval(t *testing.T) {
	for _, kind := range []string{"explicit", "implicit", "deny", "host", "host-to-escape", "escape-to-host", "revoked", "tightened", "failed", "changed-args", "restart"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r := &workspaceTestRunner{verdict: "ask"}
			if strings.HasPrefix(kind, "host") {
				r.verdict = "allow"
			}
			cfg := workspaceTestConfig(r)
			cfg.Root = t.TempDir()
			cfg.Policy = core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
				return core.Decision{Verdict: "ask", Reason: "host gate"}, nil
			})
			e, task := hostToolTask(t, cfg)
			args := map[string]any{"argv": []string{"program", "a b", "--flag"}}
			if kind == "explicit" {
				args = map[string]any{"command": "echo 'a b'", "shell": "sh", "sandbox_permissions": "require_escalated", "justification": "access external target"}
			}
			call := resourceCall("exec_command", args)
			res, err := e.Tools().Call(ctx, task, call, Key("cmd"))
			if err != nil || res.State != "Pending" || len(r.runs) != 0 {
				t.Fatal(res, err)
			}
			ap, err := e.Approvals().Get(ctx, res.ApprovalID)
			if err != nil || ap.Root != cfg.Root || ap.Command != string(call.Args) || ap.Applicant == "" || !ap.ExpiresAt.IsZero() || ap.WorkspaceEscalation != (r.verdict == "ask") || strings.Contains(ap.Risk, "单次命令获得该用户全部文件权限") != ap.WorkspaceEscalation || ap.WorkspaceEscalation && !strings.Contains(ap.Risk, "external target") {
				t.Fatal(ap, err)
			}
			choice := Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}
			if _, err = e.Approvals().Resolve(ctx, choice, Expect(2)); !errors.Is(err, core.ErrConflict) {
				t.Fatal(err)
			}
			want := "Denied"
			switch kind {
			case "deny":
				choice.Choice = core.Deny
			case "host-to-escape":
				r.verdict = "ask"
			case "escape-to-host":
				r.verdict = "allow"
			case "revoked":
				r.probe = func(tc core.ToolContext) {
					if tc.ActionID != "" {
						if _, err := e.Policy().Revoke(ctx, grantKey(ap.ID), "cancel"); err != nil {
							t.Fatal(err)
						}
					}
				}
			case "tightened":
				if _, err = e.Policy().Set(ctx, "one", core.ReadOnly); err != nil {
					t.Fatal(err)
				}
			case "restart":
				e.commandEpoch = uid()
			case "changed-args":
				err = e.update(ctx, func(tx Transaction) error {
					c, err := get[callRow](tx, "tool_calls", res.CallID)
					if err != nil {
						return err
					}
					c.Call.Args = raw(map[string]any{"argv": []string{"different"}})
					return put(tx, "tool_calls", res.CallID, c)
				})
				if err != nil {
					t.Fatal(err)
				}
			case "failed":
				r.failure = errors.New("failed")
				want = "Failed"
			default:
				want = "Succeeded"
			}
			_, err = e.Approvals().Resolve(ctx, choice, Expect(1), Key("decision"))
			if kind == "tightened" || kind == "changed-args" || kind == "restart" {
				if err == nil || len(r.runs) != 0 {
					t.Fatal(err, r.runs)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = e.Approvals().Resolve(ctx, choice, Expect(1), Key("decision")); err != nil {
				t.Fatal(err)
			}
			if _, err = e.Approvals().Resolve(ctx, choice, Expect(1)); !errors.Is(err, core.ErrConflict) {
				t.Fatal(err)
			}
			got, err := e.Tools().Call(ctx, task, call, Key("cmd"))
			if err != nil || got.CallID != res.CallID || got.State != want {
				t.Fatal(got, got.Failure, err)
			}
			if want == "Denied" {
				if len(r.runs) != 0 {
					t.Fatal(r.runs)
				}
				return
			}
			if len(r.runs) != 1 {
				t.Fatal(r.runs)
			}
			tc := r.runs[0]
			if tc.Mode != core.WorkspaceWrite || tc.WorkspaceEscalated != ap.WorkspaceEscalation || tc.WorkspaceEscalated && tc.AllowBackground || tc.CallID != res.CallID || tc.Root != ap.Root || !bytes.Equal(tc.Call.Args, call.Args) {
				t.Fatal(tc)
			}
			if grants := bucketRows[grantRow](t, e, "grants"); len(grants) != 1 || grants[0].Used != 1 {
				t.Fatal(grants)
			}
		})
	}
}

func TestWorkspaceCommandSchemaAndSandbox(t *testing.T) {
	for _, missing := range []string{"job_input", "job_list"} {
		r := &workspaceTestRunner{verdict: "allow"}
		cfg := workspaceTestConfig(r)
		cfg.Toolset = cfg.Toolset.Without(missing)
		e, task := hostToolTask(t, cfg)
		defs, err := e.Tools().Search(t.Context(), task, "exec_command")
		if err != nil || len(defs) != 1 || bytes.Contains(defs[0].Schema, raw("tty")) || !bytes.Contains(defs[0].Schema, raw("sandbox_permissions")) {
			t.Fatal(defs, err)
		}
		call := resourceCall("exec_command", map[string]any{"argv": []string{"ok"}})
		res, err := e.Tools().Call(t.Context(), task, call)
		if err != nil || res.State != "Succeeded" || len(r.runs) != 1 || r.runs[0].WorkspaceEscalated || r.runs[0].Mode != core.WorkspaceWrite {
			t.Fatal(res, err, r.runs)
		}
		for _, extra := range []map[string]any{{"workspace_escalated": true}, {"WorkspaceEscalated": true}, {"sandbox_permissions": "require_escalated"}, {"tty": true}, {"sandbox_permissions": "require_escalated", "justification": "outside"}} {
			extra["argv"] = []string{"unsafe"}
			got, err := e.Tools().Call(t.Context(), task, resourceCall("exec_command", extra))
			if err == nil && got.State != "Denied" || len(r.runs) != 1 {
				t.Fatal(extra, got, err)
			}
		}
	}
}

func TestWorkspaceCommandJobReplacement(t *testing.T) {
	ctx := t.Context()
	r := &workspaceTestRunner{verdict: "allow"}
	cfg := workspaceTestConfig(r)
	cfg.Policy = core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name == "job_input" {
			return core.Decision{Verdict: "ask"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	e, task := hostToolTask(t, cfg)
	launch, err := e.Tools().Call(ctx, task, resourceCall("exec_command", map[string]any{"tty": true, "argv": []string{"shell"}}))
	if err != nil || launch.State != "Succeeded" {
		t.Fatal(launch, err)
	}
	input, err := e.Tools().Call(ctx, task, resourceCall("job_input", map[string]string{"job_id": "interactive", "chars": "ok"}))
	if err != nil || input.State != "Pending" {
		t.Fatal(input, err)
	}
	err = e.update(ctx, func(tx Transaction) error {
		job, err := get[jobRow](tx, "jobs", "interactive")
		if err != nil {
			return err
		}
		job.ProcessRef = "replacement"
		return put(tx, "jobs", job.ID, job)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: input.ApprovalID, Choice: core.AllowOnce}, Expect(1))
	if !errors.Is(err, core.ErrDenied) || len(r.runs) != 1 {
		t.Fatal(err, r.runs)
	}
}

func TestWorkspaceCommandJobOrigin(t *testing.T) {
	for _, mode := range []core.AccessMode{core.WorkspaceWrite, core.FullAccess} {
		r := &workspaceTestRunner{verdict: "allow"}
		cfg := workspaceTestConfig(r)
		cfg.Mode = mode
		e, task := hostToolTask(t, cfg)
		res, err := e.Tools().Call(t.Context(), task, resourceCall("exec_command", map[string]any{"tty": true, "argv": []string{"shell"}}))
		if err != nil || res.State != "Succeeded" {
			t.Fatal(res, err)
		}
		if _, err = e.Policy().Set(t.Context(), "one", core.WorkspaceWrite); err != nil {
			t.Fatal(err)
		}
		res, err = e.Tools().Call(t.Context(), task, resourceCall("job_input", map[string]string{"job_id": "interactive", "chars": "echo ok\n"}))
		if err != nil || mode == core.FullAccess && (res.State != "Denied" || len(r.runs) != 1) || mode == core.WorkspaceWrite && (res.State != "Succeeded" || len(r.runs) != 2 || r.runs[1].WorkspaceEscalated) {
			t.Fatal(mode, res, err, r.runs)
		}
	}
}
