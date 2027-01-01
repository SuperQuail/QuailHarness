package local_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestAutoReviewInteractiveInput(t *testing.T) {
	var launches, inputs atomic.Int32
	reviewer := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		var ev struct {
			Tool struct{ Name string }
		}
		if len(req.Messages) != 1 || json.Unmarshal([]byte(req.Messages[0].Text), &ev) != nil {
			return core.Reply{}, errors.New("invalid tool evidence")
		}
		switch ev.Tool.Name {
		case "exec_command":
			launches.Add(1)
		case "job_input":
			inputs.Add(1)
		}
		return core.Reply{Text: `{"decision":"allow","risk":"low","reason":"interactive test"}`}, nil
	})
	s := openLocal(t, core.AutoApprove, toolset.Of(toolset.Commands, toolset.Jobs), app.WithModels(app.ModelMap{"review": reviewer}))
	if _, err := s.engine.Models().Bind(s.ctx, app.Binding{Purpose: app.PurposeApproval, ModelID: "review"}); err != nil {
		t.Fatal(err)
	}
	checkLocalTTY(t, s)
	if launches.Load() != 1 || inputs.Load() != 1 {
		t.Fatalf("unexpected review counts for launch=%d and input=%d", launches.Load(), inputs.Load())
	}
}

// Exercise the whole model -> App -> local process path, including the real
// filesystem effects. Only the reviewer and main model are scripted.
func TestAutoReviewOutsideWorkspace(t *testing.T) {
	var attempts atomic.Int32
	reviewer := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if len(req.Tools) != 0 || len(req.Messages) != 1 || !strings.Contains(req.Messages[0].Text, "outside.txt") {
			return core.Reply{}, errors.New("missing target in review evidence")
		}
		if attempts.Add(1) == 1 {
			return core.Reply{Text: `{"decision":"allow","risk":"low","reason":"requested test output"}`}, nil
		}
		return core.Reply{Text: `{"decision":"ask","risk":"medium","reason":"confirm destination"}`}, nil
	})
	s := openLocal(t, core.AutoApprove, toolset.Of(toolset.Commands), app.WithModels(app.ModelMap{"review": reviewer}))
	if _, err := s.engine.Models().Bind(s.ctx, app.Binding{Purpose: app.PurposeApproval, ModelID: "review"}); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.Rel(s.root, filepath.Join(t.TempDir(), "outside.txt"))
	if err != nil || filepath.IsLocal(path) {
		t.Fatalf("expected a sibling test directory, got %q (%v)", path, err)
	}
	args := workspaceAppend(filepath.ToSlash(path))
	out := s.call(t, "exec_command", args, "")
	out.checkExit(t, 0)
	workspaceReceipt(t, s, out.run, false, false)
	want := "started\n"
	workspaceFile(t, s, path, want)
	for i, choice := range []core.Choice{core.Deny, core.AllowOnce, core.Deny} {
		run, data := workspacePropose(t, s, args)
		if run.WaitReason != "approval" || run.ApprovalID == "" || attempts.Load() != int32(i+2) {
			t.Fatalf("turn %d: expected a new review and no dispatch, got %+v", i, run)
		}
		ap, err := s.engine.Approvals().Get(s.ctx, run.ApprovalID)
		if err != nil || ap.WorkspaceEscalation || ap.ReviewID == "" || ap.Arguments != string(data) || !strings.Contains(ap.Risk, "confirm destination") {
			t.Fatalf("approval = %+v, %v", ap, err)
		}
		workspaceFile(t, s, path, want)
		resolution := app.Resolution{ApprovalID: ap.ID, Choice: choice}
		if _, err = s.engine.Approvals().Resolve(s.ctx, resolution, app.Expect(ap.Version)); err != nil {
			t.Fatal(err)
		}
		if _, err = s.engine.Approvals().Resolve(s.ctx, resolution, app.Expect(ap.Version)); !errors.Is(err, core.ErrConflict) {
			t.Fatalf("repeated resolution: %v", err)
		}
		done, err := s.engine.Runs().Wait(s.ctx, run.RunID)
		if err != nil || done.State != "Succeeded" || attempts.Load() != int32(i+2) {
			t.Fatalf("resume = %+v, err=%v, attempts=%d", done, err, attempts.Load())
		}
		select {
		case msg := <-s.results:
			var result localReply
			if len(msg.Parts) != 1 || msg.Parts[0].Failed != (choice == core.Deny) || json.Unmarshal([]byte(msg.Text), &result) != nil {
				t.Fatalf("bad feedback: %+v", msg)
			}
			if choice == core.AllowOnce {
				result.checkExit(t, 0)
				workspaceReceipt(t, s, run.RunID, false, false)
				want += "started\n"
			}
		default:
			t.Fatal("no tool response after human resolution")
		}
		workspaceFile(t, s, path, want)
		audit, err := s.engine.ApprovalReviews(s.ctx, run.RunID, app.Page{})
		if err != nil || len(audit.Items) != 1 || audit.Items[0].Decision != "ask" || audit.Items[0].ID != ap.ReviewID || (audit.Items[0].ConsumedAt != nil) != (choice == core.AllowOnce) {
			t.Fatalf("wrong decision or consumption: %+v (%v)", audit, err)
		}
	}
}
