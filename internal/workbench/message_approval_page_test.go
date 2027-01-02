package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestMessagePageActiveApprovalAndAppend(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	write, _ := core.BuiltinTool("write_file")
	entered, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	e, err := app.Open(ctx, app.Config{DataDir: t.TempDir(), Root: t.TempDir(), Mode: core.WorkspaceWrite, Toolset: toolset.Only("write_file"),
		Policy: core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
			if tc.Call.Tool.Name == "write_file" {
				return core.Decision{Verdict: "ask"}, nil
			}
			return core.Decision{Verdict: "allow"}, nil
		}),
		Model: core.ModelFunc(func(ctx context.Context, r core.Request) (core.Reply, error) {
			if r.Messages[len(r.Messages)-1].Text == "previous" {
				return core.Reply{Text: "previous reply", ReasoningSummary: "previous summary"}, nil
			}
			first.Do(func() {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
			return core.Reply{ReasoningSummary: "new summary", Calls: []core.ProposedCall{{CallID: "ask", Tool: write.Ref, Args: json.RawMessage(`{"path":"sandbox.txt","content":"test"}`)}}}, nil
		})})
	startupCheck(t, err)
	defer e.Close()
	defer cancel()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: "local"})
	startupCheck(t, err)
	prior, err := s.Chat(ctx, "previous")
	startupCheck(t, err)
	if prior.State != "Succeeded" {
		t.Fatal(prior.State)
	}
	type result struct {
		r   app.RunResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		r, err := s.Chat(ctx, "repeat", app.Key("workbench/"+windowRequestID(200)))
		done <- result{r, err}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	active, err := e.LatestRunForSession(ctx, s.ID)
	startupCheck(t, err)
	if active.ID == prior.RunID || active.State != "Running" {
		t.Fatal("missing running send")
	}
	for range 2 {
		_, err = e.Runs().Append(ctx, active.ID, "repeat", app.Expect(active.Version), app.Key("workbench/"+windowRequestID(201)))
		startupCheck(t, err)
	}
	close(release)
	var pending app.RunResult
	select {
	case v := <-done:
		startupCheck(t, v.err)
		pending = v.r
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if pending.RunID != active.ID || pending.WaitReason != "approval" || pending.ApprovalID == "" {
		t.Fatal("missing new approval", pending.State, pending.WaitReason)
	}
	reads := context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{"local": e, "unrelated": e})
	h := &host{mode: core.WorkspaceWrite}
	q := request{Op: "messages", WorkspaceID: "local", SessionID: s.ID, Limit: 1}
	var seq int64
	for i := 0; i < 4; i++ {
		v, err := h.call(reads, q, nil)
		startupCheck(t, err)
		if v["latest"] != (i == 0) || v["loadFailed"] == true || v["historyOnly"] == true {
			t.Fatal("invalid page", i)
		}
		lines := v["messages"].([]object)
		if len(lines) != 1 || lines[0]["lineID"] == nil || lines[0]["lineID"] == "" {
			t.Fatal("invalid count or identity", i, len(lines))
		}
		m := lines[0]
		expected := active.ID
		if i >= 2 {
			expected = prior.RunID
		}
		if m["runID"] != expected {
			t.Fatal("wrong run", i)
		}
		acts := v["activity"].([]object)
		if len(acts) == 0 {
			t.Fatal("no projected activity", i)
		}
		for _, a := range acts {
			if a["runID"] != expected {
				t.Fatal("activity leak", i)
			}
		}
		if i == 0 {
			if v["approvalID"] != pending.ApprovalID || v["runID"] != active.ID || v["session"].(object)["verified"] != true || m["requestKey"] != windowRequestID(201) || m["role"] != "user" {
				t.Fatal("approval or append receipt missing")
			}
			seq = m["seq"].(int64)
			if seq <= 0 {
				t.Fatal("append event missing")
			}
			if _, err := h.call(reads, request{Op: "approvalInfo", WorkspaceID: "local", SessionID: s.ID, RunID: active.ID, ApprovalID: pending.ApprovalID}, nil); err != nil {
				t.Fatal(err)
			}
		} else if v["approvalID"] != nil || v["runID"] != "" || v["failureReason"] != nil || v["sessionVersion"] != nil || v["session"].(object)["verified"] != false {
			t.Fatal("old page gained authority", i)
		}
		if i == 1 && (m["seq"] != int64(0) || m["requestKey"] != windowRequestID(200)) {
			t.Fatal("original input changed")
		}
		if i == 2 && m["role"] != "assistant" {
			t.Fatal("expected reply-only page")
		}
		denied := q
		denied.WorkspaceID = "unrelated"
		if out, err := h.call(reads, denied, nil); out != nil || !errors.Is(err, core.ErrDenied) {
			t.Fatal("foreign read", i)
		}
		q.Before, _ = v["previous"].(string)
		if (i < 3) != (q.Before != "") {
			t.Fatal("unexpected cursor", i)
		}
	}
	// Tool/system rows and missing identities must not lose the active run or broaden App access.
	ids := activityRunIDs([]core.Message{{RunID: prior.RunID, Role: "tool"}, {RunID: prior.RunID, Role: "system"}, {Role: "assistant"}}, active.ID)
	if !reflect.DeepEqual(ids, []string{prior.RunID, active.ID}) {
		t.Fatal("active run injection")
	}
	selected, err := s.SessionActivity(ctx, []string{prior.RunID})
	startupCheck(t, err)
	if len(selected) == 0 {
		t.Fatal("absent prior")
	}
	for _, a := range selected {
		if a.RunID != prior.RunID {
			t.Fatal("App included unrequested run")
		}
	}
	full, err := displaySession(ctx, e, s, request{SessionID: s.ID, Limit: 100}, nil)
	startupCheck(t, err)
	checkReplayPages(t, ctx, e, s.ID, full["messages"].([]object), full["activity"].([]object))
	t.Logf("pages=4 original=0 appendSeq=%d duplicateAppend=0 approval=true scopeDenials=4", seq)
}
