package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

func TestApprovalAndDeleteRequireCurrentScope(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	write, _ := core.BuiltinTool("write_file")
	e, err := app.Open(ctx, app.Config{
		DataDir: t.TempDir(), Root: t.TempDir(), Mode: core.WorkspaceWrite, Toolset: toolset.Only("write_file"),
		Policy: core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
			if tc.Call.Tool.Name == "write_file" {
				return core.Decision{Verdict: "ask"}, nil
			}
			return core.Decision{Verdict: "allow"}, nil
		}),
		Model: core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
			if r.Messages[len(r.Messages)-1].Text == "prior" {
				return core.Reply{Text: "prior answer", ReasoningSummary: "prior activity"}, nil
			}
			if r.Messages[len(r.Messages)-1].Role == "tool" {
				return core.Reply{Text: "done"}, nil
			}
			return core.Reply{Calls: []core.ProposedCall{{CallID: "ask", Tool: write.Ref, Args: json.RawMessage(`{"path":"sample.txt","content":"test"}`)}}}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "local"})
	if err != nil {
		t.Fatal(err)
	}
	prior, err := s.Chat(ctx, "prior")
	if err != nil || prior.State != "Succeeded" {
		t.Fatal(prior.State, err)
	}
	pending, err := s.Chat(ctx, "request approval")
	if err != nil || pending.ApprovalID == "" || pending.WaitReason != "approval" {
		t.Fatal("approval was not created", err, pending.State)
	}
	// Two aliases resolving to the same database cannot cross scope.
	ctx = context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{"local": e, "foreign": e})
	h := &host{mode: core.WorkspaceWrite}
	read := request{Op: "messages", WorkspaceID: "local", SessionID: s.ID, Limit: 1}
	latest, err := h.call(ctx, read, nil)
	if err != nil || latest["approvalID"] != pending.ApprovalID || latest["runID"] != pending.RunID || latest["latest"] != true || latest["previous"] == nil {
		t.Fatal("missing live approval", latest, err)
	}
	read.Before = latest["previous"].(string)
	older, err := h.call(ctx, read, nil)
	if err != nil || older["latest"] != false || older["runID"] != "" || older["approvalID"] != nil || older["sessionVersion"] != nil || older["session"].(object)["verified"] != false {
		t.Fatal("historical controls", older, err)
	}
	acts := older["activity"].([]object)
	if len(acts) != 1 || acts[0]["runID"] != prior.RunID || acts[0]["summary"] != "prior activity" || older["messages"].([]object)[0]["role"] != "assistant" {
		t.Fatal("incorrect reply-only activity", older)
	}
	read.WorkspaceID = "foreign"
	if data, err := h.call(ctx, read, nil); !errors.Is(err, core.ErrDenied) || data != nil {
		t.Fatal("foreign history was readable", err)
	}
	q := request{WorkspaceID: "foreign", SessionID: s.ID, ApprovalID: pending.ApprovalID, Key: "decision", Decision: string(core.Deny)}
	for _, op := range []string{"approvalInfo", "approval"} {
		q.Op = op
		if data, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) || data != nil {
			t.Fatal("foreign scope reached approval", op, err)
		}
	}
	if data, err := h.preview(ctx, []target{{"foreign", s.ID}}); !errors.Is(err, core.ErrDenied) || data != nil {
		t.Fatal("foreign scope reached deletion preview", err)
	}
	q.WorkspaceID, q.Op = "local", "approvalInfo"
	info, err := h.call(ctx, q, nil)
	if err != nil || info["version"] == nil {
		t.Fatal("valid approval no longer readable", err)
	}
	q.Op, q.Version = "approval", info["version"].(int64)
	q.RunID = prior.RunID
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatal("old run was accepted as approval owner", err)
	}
	q.RunID = pending.RunID
	for _, op := range []string{"runControl", "watch"} {
		mismatch := request{Op: op, WorkspaceID: "local", SessionID: "another", RunID: pending.RunID, Key: "wrong-session", Action: "cancel", Version: latest["version"].(int64)}
		if _, err := h.call(ctx, mismatch, func(object) error { return core.ErrConflict }); !errors.Is(err, core.ErrDenied) {
			t.Fatal("conflicting run binding", op, err)
		}
	}
	if h.revision.Load() != 0 {
		t.Fatal("reading or rejecting approval changed the journal")
	}
	if _, err := h.call(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	if events := replayState(t, h, 0); len(events) != 2 || events[0]["kind"] != "approval.changed" || events[0]["sessionID"] != s.ID {
		t.Fatal(events)
	}
}

func TestRemoteCatalogReadsNeverDial(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	calls := 0
	cfg := catalog.Config{DataDir: dir, Remote: func(_ context.Context, w catalog.Workspace) (catalog.Remote, error) {
		calls++
		return policyRemote{root: w.Root}, nil
	}}
	m, err := catalog.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	w, err := m.OpenWorkspace(ctx, catalog.OpenInput{Host: "example", Root: "/checkout"})
	if err != nil {
		_ = m.Close()
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = catalog.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := &host{manager: m, ssh: true}
	for _, q := range []request{{Op: "bootstrap"}, {Op: "workspaceSessions", WorkspaceID: w.ID}, {Op: "searchSessions", Text: "example"}} {
		out, err := h.call(ctx, q, nil)
		if err != nil || calls != 1 {
			t.Fatal("unexpected connection during display", q.Op, calls, err)
		}
		if q.Op == "bootstrap" && out["workspaces"].([]object)[0]["unavailable"] != true {
			t.Fatal("disconnected remote treated as connected")
		}
	}
}
