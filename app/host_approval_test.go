package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestChildReviewRequiresHuman(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		approvalAllow("delegate inspection"), approvalAsk("medium", "confirm this command"),
	}}
	ref := approvalToolRef(t, "exec_command")
	var proposed atomic.Bool
	main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isChildRequest(req) && !proposed.Swap(true) {
			return core.Reply{Calls: []core.ProposedCall{{CallID: "inspect", Tool: ref, Args: raw(map[string]any{"argv": []string{"echo", "ok"}})}}}, nil
		}
		return core.Reply{Text: "done"}, nil
	})
	runner := &approvalCountRunner{}
	e, s := approvalReviewEngineWithMain(t, main, reviewer, core.AutoApprove, runner)
	bindApprovalModel(t, e)
	pending, err := s.Chat(ctx, "check output", DelegateTo("default", "inspect output"))
	if err != nil || pending.WaitReason != "approval" || runner.count() != 0 {
		t.Fatalf("child must wait for approval: %+v, %v", pending, err)
	}
	ap, err := e.Approvals().Get(ctx, pending.ApprovalID)
	if err != nil || ap.Purpose != "exec_command" || ap.ReviewID == "" || ap.Applicant == "" || ap.Applicant == ap.TaskID {
		t.Fatalf("child request = %+v (%v)", ap, err)
	}
	decision := Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}
	child := context.WithValue(ctx, childIdentity{}, ap.Applicant)
	if _, err = e.Approvals().Resolve(child, decision, Expect(ap.Version)); !errors.Is(err, core.ErrDenied) || runner.count() != 0 {
		t.Fatalf("child self-approval: %v, executions=%d", err, runner.count())
	}
	if _, err = e.Approvals().Resolve(ctx, decision, Expect(ap.Version)); err != nil {
		t.Fatal(err)
	}
	done, err := e.Runs().Wait(ctx, pending.RunID)
	if err != nil || done.State != "Succeeded" || reviewer.count() != 2 || runner.count() != 1 {
		t.Fatalf("result=%+v err=%v reviews=%d executions=%d", done, err, reviewer.count(), runner.count())
	}
}

func TestApprovalReviewPlanHumanDecision(t *testing.T) {
	for _, change := range []string{"allow", "stale", "cancel"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAsk("low", "confirm delegation")}}
			var children atomic.Int32
			main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				if isChildRequest(req) {
					children.Add(1)
					return core.Reply{Text: "child report"}, nil
				}
				return core.Reply{Text: "done"}, nil
			})
			e, s := approvalReviewEngineWithMain(t, main, reviewer, core.AutoApprove, &approvalCountRunner{})
			bindApprovalModel(t, e)
			pending, err := s.Chat(ctx, "delegate", DelegateTo("default", "inspect the report"))
			if err != nil || pending.WaitReason != "approval" || pending.ApprovalID == "" || children.Load() != 0 {
				t.Fatalf("delegation did not wait: %+v, %v", pending, err)
			}
			ap, err := e.Approvals().Get(ctx, pending.ApprovalID)
			if err != nil || ap.Purpose != "agent_spawn" || ap.ReviewID == "" || !strings.Contains(ap.Arguments, "inspect the report") {
				t.Fatalf("approval = %+v, %v", ap, err)
			}
			run, err := e.Runs().Status(ctx, pending.RunID)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "cancel":
				_, err = e.Runs().Cancel(ctx, run.ID, "stop delegation", Expect(run.Version))
			case "stale":
				_, err = e.Runs().Append(ctx, run.ID, "Do not delegate after all", Expect(run.Version))
			}
			if err != nil {
				t.Fatal(err)
			}
			choice := Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}
			if change == "allow" {
				if _, err = e.Approvals().Resolve(ctx, choice, Expect(ap.Version)); err != nil {
					t.Fatal(err)
				}
			} else if change == "stale" {
				if _, err = e.Approvals().Resolve(ctx, choice, Expect(ap.Version)); !errors.Is(err, core.ErrConflict) {
					t.Fatalf("superseded approval accepted: %v", err)
				}
			}
			done, err := e.Runs().Wait(ctx, run.ID)
			if err != nil || reviewer.count() != 1 {
				t.Fatalf("completion = %+v, %v, reviews=%d", done, err, reviewer.count())
			}
			if _, err = e.Approvals().Resolve(ctx, choice, Expect(ap.Version)); !errors.Is(err, core.ErrConflict) {
				t.Fatalf("repeated decision accepted: %v", err)
			}
			approved := change == "allow"
			if approved && (done.State != "Succeeded" || children.Load() != 1) || !approved && children.Load() != 0 {
				t.Fatalf("unexpected dispatch: %+v, children=%d", done, children.Load())
			}
			audit, err := e.ApprovalReviews(ctx, run.ID, Page{})
			if err != nil || len(audit.Items) != 1 || audit.Items[0].Decision != "ask" || (audit.Items[0].ConsumedAt != nil) != approved {
				t.Fatalf("delegation audit = %+v %v", audit, err)
			}
			if aps, err := e.Approvals().Pending(ctx, s.Scope); err != nil || len(aps) != 0 {
				t.Fatalf("orphan approval = %+v, %v", aps, err)
			}
		})
	}
}
