package app

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Delegating to a narrower role must keep both the review requirement and
// the role's own execution ceiling. A missing reviewer after the spawn must
// leave the runner untouched.
func TestSessionApprovalFollowsRestrictedRole(t *testing.T) {
	for _, mode := range []core.AccessMode{core.ReadOnly, core.WorkspaceWrite} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := integrationContext(t)
			var spawned atomic.Bool
			name, args := "read_file", `{"path":"test.txt"}`
			if mode == core.WorkspaceWrite {
				name, args = "write_file", `{"path":"test.txt","content":"ok"}`
			}
			main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				if isChildRequest(req) && req.Messages[len(req.Messages)-1].Role != "tool" {
					spawned.Store(true)
					return core.Reply{Calls: []core.ProposedCall{callForTest("child", name, args)}}, nil
				}
				return core.Reply{Text: "done"}, nil
			})
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("delegate")}}
			runner := &approvalCountRunner{}
			e := mustOpen(t, Config{Model: main, Mode: core.AutoApprove, Runner: runner, Root: t.TempDir(),
				Models: ModelMap{"review": reviewer}, Toolset: toolset.Coding().With(toolset.Delegation),
				ApprovalModelID: func() string {
					if spawned.Load() {
						return ""
					}
					return "review"
				}})
			s := mustCreate(t, e, SessionConfig{Scope: "workspace", Delegates: []Delegate{{Name: "worker", When: "Check.", Mode: mode, Toolset: toolset.Only(name)}}})
			res, err := s.Chat(ctx, "inspect", DelegateTo("worker", "check"))
			if err != nil || res.State != "Succeeded" {
				t.Fatal(res, err)
			}
			audit, err := e.ApprovalReviews(ctx, res.RunID, Page{})
			failed := slices.ContainsFunc(audit.Items, func(r ApprovalReview) bool {
				return r.Tool.Name == name && r.Mode == mode && r.FailureReason == "unavailable"
			})
			if err != nil || runner.count() != 0 || len(audit.Items) != 2 || !failed {
				t.Fatalf("executions=%d, reviews=%d, err=%v", runner.count(), len(audit.Items), err)
			}
		})
	}
}

func TestSessionApprovalChildCommandKeepsSandboxAndHumanGate(t *testing.T) {
	for _, preflight := range []string{"allow", "ask", "deny"} {
		t.Run(preflight, func(t *testing.T) {
			ctx := integrationContext(t)
			runner := &workspaceTestRunner{verdict: preflight}
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
				approvalAllow("delegate"), approvalAsk("medium", "confirm the command"),
			}}
			e := mustOpen(t, Config{Model: core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
				if isChildRequest(r) && r.Messages[len(r.Messages)-1].Role != "tool" {
					return core.Reply{Calls: []core.ProposedCall{callForTest("cmd", "exec_command", `{"argv":["echo","ok"]}`)}}, nil
				}
				return core.Reply{Text: "done"}, nil
			}), Mode: core.AutoApprove, Root: t.TempDir(), Runner: runner, Toolset: toolset.Coding().With(toolset.Delegation),
				Models: ModelMap{"review": reviewer}, ApprovalModelID: func() string { return "review" }})
			s := mustCreate(t, e, SessionConfig{Scope: "workspace", Delegates: []Delegate{{Name: "worker", When: "Run.", Mode: core.WorkspaceWrite}}})
			res, err := s.Chat(ctx, "check", DelegateTo("worker", "inspect"))
			if err != nil || len(runner.runs) != 0 {
				t.Fatal(res, err, runner.runs)
			}
			if preflight != "allow" {
				if res.State != "Succeeded" || res.ApprovalID != "" || reviewer.count() != 1 {
					t.Fatal(res, reviewer.count())
				}
				return
			}
			if res.WaitReason != "approval" || reviewer.count() != 2 {
				t.Fatal(res, reviewer.count())
			}
			if _, err := s.SetOptions(ctx, SessionConfig{ModelID: s.ModelID, Mode: core.ReadOnly, Toolset: toolset.None()}, Expect(s.Version)); !errors.Is(err, core.ErrBusy) {
				t.Fatal(err)
			}
			ap, err := e.Approvals().Get(ctx, res.ApprovalID)
			if err != nil || ap.ReviewID == "" || ap.WorkspaceEscalation {
				t.Fatal(ap, err)
			}
			if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(ap.Version)); err != nil {
				t.Fatal(err)
			}
			if result, err := e.Runs().Wait(ctx, res.RunID); err != nil || result.State != "Succeeded" || reviewer.count() != 2 || len(runner.runs) != 1 || runner.runs[0].Mode != core.WorkspaceWrite || runner.runs[0].WorkspaceEscalated {
				t.Fatal(result, err, runner.runs)
			}
		})
	}
}
