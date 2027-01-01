package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func exactRows(t *testing.T, db *sql.DB, count int, query string, args ...any) {
	t.Helper()
	if got := scalar(t, db, query, args...); got != count {
		t.Errorf("got %d rows, want %d: %s (%v)", got, count, query, args)
	}
}

func checkCoverageDeletion(t *testing.T, e *Engine, dir, sessionID string, ownedBuckets, sharedBuckets []string) {
	t.Helper()
	ctx := t.Context()
	s, err := e.Sessions().Get(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Sessions().Delete(ctx, sessionID, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, dir)
	verifyDatabase(t, db)
	for _, tbl := range []string{"quail_sessions", "quail_messages", "quail_runs", "quail_events", "quail_usage_records"} {
		exactRows(t, db, 0, "SELECT count(*) FROM "+tbl)
	}
	for _, b := range ownedBuckets {
		exactRows(t, db, 0, "SELECT count(*) FROM quail_records WHERE bucket=?", b)
	}
	for _, b := range sharedBuckets {
		if scalar(t, db, "SELECT count(*) FROM quail_records WHERE bucket=?", b) == 0 {
			t.Errorf("dropped shared bucket %s", b)
		}
	}
}

func TestRelationalCoverageDelegation(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	cfg := Config{DataDir: t.TempDir(), ModelID: "host", Model: core.ModelFunc(calls.generate),
		Toolset: toolset.Of(toolset.Delegation, toolset.Discovery, toolset.ArtifactRead)}
	e := mustOpen(t, cfg)
	if _, err := e.Models().Bind(ctx, Binding{Scope: "team", Purpose: "chat", ModelID: "host"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetPrice(ctx, PriceVersion{ModelID: "host", Revision: "r1", InputMicroUSDPerMillion: 750, OutputMicroUSDPerMillion: 1200}); err != nil {
		t.Fatal(err)
	}
	template, err := e.Context().SaveTemplate(ctx, Template{Name: "inspect", Source: "Inspect as {{.Role}}"})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := e.Agents().SaveProfile(ctx, Profile{Name: "auditor", Prompt: template, Mode: core.ReadOnly,
		Toolset: toolset.Only("tool_search", "artifact_read")})
	if err != nil {
		t.Fatal(err)
	}
	s := mustCreate(t, e, SessionConfig{Scope: "team", Delegates: []Delegate{{ProfileID: profile.ID, When: "verify"}}})
	run, err := s.Send(ctx, "review")
	if err != nil {
		t.Fatal(err)
	}
	parent := calls.next(t, ctx, false)

	first, err := e.Tasks().Create(ctx, TaskSpec{ParentID: run.TaskID, Goal: "prepare"})
	if err != nil {
		t.Fatal(err)
	}
	next, err := e.Tasks().Create(ctx, TaskSpec{ParentID: run.TaskID, Goal: "consume", Dependencies: []string{first.ID}})
	if err != nil || next.State != "Queued" {
		t.Fatal(next, err)
	}
	for _, id := range []string{first.ID, next.ID} {
		task, err := e.Tasks().Get(ctx, id)
		if err != nil || task.State != "Running" {
			t.Fatal(task, err)
		}
		_, err = e.FinishTask(ctx, TaskCompletion{TaskID: id, State: "Succeeded", Note: "checked", Evidence: []string{"local check"}}, Expect(task.Version))
		if err != nil {
			t.Fatal(err)
		}
	}

	packet, err := e.Publish(ctx, run.TaskID, "notes.txt", []byte("read me"))
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "verify", ProfileID: profile.ID})
	if err != nil {
		t.Fatal(err)
	}
	receiver := calls.next(t, ctx, true)
	if _, err = e.Agents().Send(ctx, child.ID, "second check"); err != nil {
		t.Fatal(err)
	}
	task, err := e.Tasks().Get(ctx, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := e.Agents().Handoff(ctx, Transfer{TaskID: task.ID, TargetID: child.ID, PacketRef: packet.Ref}, Expect(task.Version))
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := e.Agents().Accept(receiver.ctx, proposal.ID, Expect(proposal.Version))
	if err != nil || accepted.State != "Accepted" {
		t.Fatal(accepted, err)
	}
	receiver.answer <- core.Reply{Text: "draft"}
	followUp := calls.next(t, ctx, true)
	if len(followUp.req.Messages) != 3 {
		t.Fatalf("child inbox: %+v", followUp.req.Messages)
	}
	followUp.answer <- core.Reply{Text: `{"summary":"verified"}`}
	if _, err = e.Agents().WaitAll(ctx, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "verified", "Succeeded")
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	exactRows(t, db, 1, "SELECT count(*) FROM quail_sessions WHERE id=? AND scope='team'", s.ID)
	exactRows(t, db, 1, "SELECT count(*) FROM quail_runs WHERE id=? AND state='Succeeded'", run.ID)
	exactRows(t, db, 2, "SELECT count(*) FROM quail_events WHERE run_id=? AND kind='agent.message' AND instance_id=?", run.ID, child.ID)
	exactRows(t, db, 4, "SELECT count(*) FROM quail_usage_records WHERE run_id=?", run.ID)
	db.Close()

	e = mustOpen(t, cfg)
	stored, err := e.Tasks().Get(ctx, next.ID)
	if err != nil || !slices.Equal(stored.Dependencies, []string{first.ID}) {
		t.Fatal(stored, err)
	}
	if result, err := e.Agents().Result(ctx, child.ID); err != nil || result.Report.Conclusion != "verified" {
		t.Fatal(result, err)
	}
	checkCoverageDeletion(t, e, cfg.DataDir, s.ID,
		[]string{"tasks", "instances", "transfers", "attempts", "leases"},
		[]string{"profiles", "prompt_templates", "prices", "model_bindings"})
}

type coverageCatalog struct{ testMCPSource }

func (*coverageCatalog) Skills(context.Context, string) ([]Skill, error) {
	return []Skill{{Name: "project/review", Version: "v1", Description: "Review", Body: "Inspect changes"}}, nil
}

func TestRelationalCoverageEffectsAndSources(t *testing.T) {
	ctx := integrationContext(t)
	source := &coverageCatalog{testMCPSource{tools: []MCPTool{{Definition: core.ToolDef{
		Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Product lookup", Schema: json.RawMessage(`{"type":"object"}`),
	}, ReadOnly: true}}}}
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "tool" {
			return core.Reply{Text: last.Text}, nil
		}
		if last.Text == "status" {
			return core.Reply{Calls: []core.ProposedCall{callForTest("status", "job_output", `{"job_id":"build1"}`)}}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{callForTest("launch", "exec_command", `{"argv":["build"],"background":true}`)}}, nil
	})
	runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		switch tc.Call.Tool.Name {
		case "write_file":
			return json.RawMessage(`{"revision":"next"}`), nil
		case "exec_command":
			return json.RawMessage(`{"job_id":"build1","process_ref":"worker/7","state":"Running"}`), nil
		case "job_output":
			var args map[string]string
			if err := json.Unmarshal(tc.Call.Args, &args); err != nil || args["process_ref"] != "worker/7" {
				return nil, core.ErrDenied
			}
			return json.RawMessage(`{"job_id":"build1","state":"Succeeded","exit_code":0}`), nil
		}
		return nil, core.ErrUnsupported
	})
	policy := core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name == "exec_command" {
			return core.Decision{Verdict: "ask", Reason: "confirm command"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	cfg := Config{DataDir: t.TempDir(), Model: model, Runner: runner, Mode: core.FullAccess, Policy: policy,
		Toolset:    toolset.Of(toolset.Discovery, toolset.Skills, toolset.Jobs, toolset.Commands, toolset.Edits),
		Extensions: source, Nodes: &testNodeConnector{}}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "one"})
	node, err := e.Nodes().Connect(ctx, NodeConfig{Name: "builder", Endpoint: "ssh://build", CredentialRef: "host"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Nodes().Disconnect(ctx, node.ID); err != nil {
		t.Fatal(err)
	}
	memory, err := e.Memory().Save(ctx, Memory{Scope: "one", Text: "review input", Source: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := e.GrantSource(ctx, SourceGrant{SessionID: s.ID, Kind: "memory", Ref: memory.ID, Purpose: "audit"})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := s.Chat(ctx, "launch")
	if err != nil || pending.ApprovalID == "" {
		t.Fatal(pending, err)
	}
	approval, err := e.Approvals().Get(ctx, pending.ApprovalID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Context().Checkpoint(ctx, approval.TaskID); err != nil {
		t.Fatal(err)
	}
	write, _ := core.BuiltinTool("write_file")
	file, err := e.Tools().Call(ctx, approval.TaskID, core.ToolCall{Tool: write.Ref,
		Args: json.RawMessage(`{"path":"stamp","expected_version":"absent","content":"checked"}`)}, Key("host-write"))
	if err != nil || file.State != "Succeeded" {
		t.Fatal(file, err)
	}
	if _, err := e.Extensions().LoadSkill(ctx, approval.TaskID, "project/review"); err != nil {
		t.Fatal(err)
	}
	defs, err := e.DiscoverMCP(ctx, approval.TaskID, "s")
	if err != nil || len(defs) != 1 {
		t.Fatal(defs, err)
	}
	if _, err = e.Tools().Load(ctx, approval.TaskID, defs[0].Ref); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: approval.ID, Choice: core.AllowOnce, Reason: "checked"},
		Expect(approval.Version), Key("approve-build")); err != nil {
		t.Fatal(err)
	}
	if done, err := e.Runs().Wait(ctx, pending.RunID); err != nil || done.State != "Succeeded" {
		t.Fatal(done, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}

	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := e.ReadSource(ctx, s.ID, grant.ID, grant.Purpose)
	if err != nil || string(data) != memory.Text {
		t.Fatal(string(data), err)
	}
	if _, err = e.RevokeSource(ctx, grant.ID, Expect(grant.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err = e.ReadSource(ctx, s.ID, grant.ID, grant.Purpose); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if done, err := s.Chat(ctx, "status"); err != nil || done.State != "Succeeded" {
		t.Fatal(done, err)
	}
	if log, err := e.Decisions(ctx, pending.RunID, Page{}); err != nil || len(log.Items) == 0 {
		t.Fatal(log, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}

	db := inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	exactRows(t, db, 1, "SELECT count(*) FROM quail_events WHERE run_id=? AND kind='approval.resolved' AND decision_reason IS NOT NULL", pending.RunID)
	exactRows(t, db, 1, "SELECT count(*) FROM quail_records WHERE bucket='jobs' AND record_key='build1'")
	db.Close()

	e = mustOpen(t, cfg)
	checkCoverageDeletion(t, e, cfg.DataDir, s.ID,
		[]string{"checkpoints", "sources", "tool_calls", "approvals", "grants", "jobs"},
		[]string{"nodes", "skills", "memory", "tools"})
}
