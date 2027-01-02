package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

const verdict = `{"decision":"ask","risk":"high","reason":"reads a private key"}`

// reviewFixture drives an AutoApprove session awaiting human confirmation.
type reviewFixture struct {
	ctx   context.Context
	e     *app.Engine
	runID string
	a     app.Approval
}

func startConfirmation(t *testing.T, tool, args string) reviewFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	var sent atomic.Bool
	main := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		if sent.Swap(true) {
			return core.Reply{Text: "finished"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{{CallID: "review-call", Tool: core.ToolRef{Name: tool}, Args: json.RawMessage(args)}}}, nil
	})
	reviewer := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: verdict}, nil
	})
	e, err := app.New(main,
		app.WithStore(app.NewMemoryStore()),
		app.WithWorkspace(t.TempDir(), core.AutoApprove),
		app.WithModels(app.ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
			if id == "reviewer" {
				return reviewer, nil
			}
			return nil, core.ErrNotFound
		})),
		app.WithToolset(toolset.Only(tool)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	if _, err := e.Models().Bind(ctx, app.Binding{Scope: "", Purpose: app.PurposeApproval, ModelID: "reviewer"}); err != nil {
		t.Fatal(err)
	}
	s, err := e.Session(ctx, "desktop-review")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Chat(ctx, "read once")
	if err != nil || res.WaitReason != "approval" || res.ApprovalID == "" {
		t.Fatalf("expected approval, got %s %s %v", res.State, res.WaitReason, err)
	}
	a, err := e.Approvals().Get(ctx, res.ApprovalID)
	if err != nil || a.ReviewID == "" || a.Purpose != tool || a.Arguments != args || a.Applicant == "" {
		t.Fatalf("missing review escalation: %+v %v", a, err)
	}
	return reviewFixture{ctx, e, res.RunID, a}
}

// Only an explicit reviewer request or a sandbox-escaping command may reach the
// page. An ordinary host ask for any other tool stays with the host.
func TestReviewable(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    app.Approval
		want bool
	}{
		{"workspace escalation", app.Approval{WorkspaceEscalation: true, Purpose: "exec_command"}, true},
		{"plain command ask", app.Approval{Purpose: "exec_command"}, false},
		{"escalation of another tool", app.Approval{WorkspaceEscalation: true, Purpose: "write_file"}, false},
		{"review request", app.Approval{ReviewID: "review-1", Purpose: "read_file"}, true},
		{"review request of a command", app.Approval{ReviewID: "review-1", Purpose: "exec_command"}, true},
	} {
		if reviewable(tc.a) != tc.want {
			t.Fatalf("%s: reviewable = %t", tc.name, reviewable(tc.a))
		}
	}
}

// The page must be able to show the tool and the untouched arguments, so a
// request without them is never opened.
func TestReviewRejectsIncompleteRequests(t *testing.T) {
	open := func(string) error { t.Fatal("opened an unusable approval"); return nil }
	for _, a := range []app.Approval{
		{Version: 1, Purpose: "read_file", Arguments: `{}`},
		{ReviewID: "r", Version: 0, Purpose: "read_file", Arguments: `{}`},
		{ReviewID: "r", Version: 1, Arguments: `{}`},
		{ReviewID: "r", Version: 1, Purpose: "read_file"},
		{ReviewID: "r", Version: 1, Purpose: "read_file", Arguments: "{not json"},
		{ReviewID: "r", Version: 1, Purpose: "read_file", Arguments: `["path"]`},
	} {
		if _, err := review(context.Background(), nil, a, assets, open); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("accepted %+v: %v", a, err)
		}
	}
}

// A reviewer request for any tool is presented with its complete arguments, and
// the human decision stays a single allow or a denial.
func TestWaitWithApprovalsOpensConfirmation(t *testing.T) {
	for _, tc := range []struct {
		tool, args, state string
	}{
		{"read_file", `{"path":".env","start":1}`, "Approved"},
		{"read_file", `{"path":".env","start":1}`, "Denied"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			f := startConfirmation(t, tc.tool, tc.args)
			var b browser
			choice := "allow_once"
			if tc.state == "Denied" {
				choice = "deny"
			}
			result, err := WaitWithApprovals(f.ctx, f.e, f.runID, assets, func(link string) error {
				if b.base != "" {
					t.Fatal("approval reopened")
				}
				b = page(t, link)
				var got map[string]any
				if json.Unmarshal([]byte(b.request(t, endpoint, "", nil, 200)), &got) != nil || len(got) != 10 ||
					got["id"] != f.a.ID || got["version"] != float64(f.a.Version) || got["purpose"] != tc.tool ||
					got["arguments"] != tc.args || got["review_id"] != f.a.ReviewID || got["risk"] != f.a.Risk ||
					got["applicant"] != f.a.Applicant {
					t.Fatalf("wrong confirmation view: %+v", got)
				}
				if b.request(t, endpoint, body(f.a, choice), nil, 200) != `{"state":"`+tc.state+`"}` {
					t.Fatal("wrong receipt")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("wait failed: %v", err)
			}
			if result.ApprovalID != "" || result.WaitReason != "" {
				t.Fatalf("run still waiting: %+v", result)
			}
			b.closed(t)
			if _, err := ReviewWorkspaceCommand(f.ctx, f.e, f.a.ID, assets, func(string) error { t.Fatal("reopened"); return nil }); err == nil {
				t.Fatal("accepted resolved approval")
			}
		})
	}
}

// A confirmation accepts one decision. A second POST is refused.
func TestConfirmationAcceptsOneDecision(t *testing.T) {
	f := startConfirmation(t, "read_file", `{"path":".env"}`)
	rec, err := ReviewWorkspaceCommand(f.ctx, f.e, f.a.ID, assets, func(link string) error {
		b := page(t, link)
		valid := body(f.a, "deny")
		for _, bad := range []string{strings.Replace(valid, "deny", "allow", 1), `{"mode":"full_access",` + valid[1:]} {
			b.request(t, endpoint, bad, nil, 400)
		}
		b.request(t, endpoint, valid, nil, 200)
		b.request(t, endpoint, valid, nil, 410)
		return nil
	})
	if err != nil || rec.ID != f.a.ID || rec.State != "Denied" {
		t.Fatalf("expected one denial, got %+v %v", rec, err)
	}
}
