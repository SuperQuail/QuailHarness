package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Keep the model pending while the host operates the task through public APIs.
func hostToolTask(t *testing.T, c Config) (*Engine, string) {
	t.Helper()
	c.DataDir = t.TempDir()
	ready := make(chan struct{})
	var once sync.Once
	c.Model = core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		once.Do(func() { close(ready) })
		<-ctx.Done()
		return core.Reply{}, ctx.Err()
	})
	e := mustOpen(t, c)
	id := hostTaskInScope(t, e, "one")
	ctx := integrationContext(t)
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return e, id
}

func hostTaskInScope(t *testing.T, e *Engine, scope string) string {
	t.Helper()
	s := mustCreate(t, e, SessionConfig{Scope: scope})
	run, err := s.Send(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return run.TaskID
}

func bucketRows[T any](t *testing.T, e *Engine, bucket string) []T {
	t.Helper()
	items, err := list[T](t.Context(), e, bucket)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func permitForTest(_ context.Context, _ core.ToolContext) (core.Decision, error) {
	return core.Decision{Verdict: "allow"}, nil
}

func writeForEffectTest() core.ToolCall {
	return resourceCall("write_file", map[string]any{"path": "test", "content": "ok", "expected_version": "absent"})
}

func TestEffectsApprovalIsAtomicAndSingleUse(t *testing.T) {
	ctx := t.Context()
	dispatches := 0
	var e *Engine
	runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		// These writes must already be committed before the first callback.
		grants := bucketRows[grantRow](t, e, "grants")
		calls := bucketRows[callRow](t, e, "tool_calls")
		if len(grants) != 1 || grants[0].Used != 1 || len(calls) != 1 || calls[0].GrantID != grants[0].ID || calls[0].EffectState != "Dispatched" || calls[0].Result.ActionID != tc.ActionID || calls[0].DispatchedAt == nil {
			t.Errorf("before dispatch: grants=%+v calls=%+v", grants, calls)
		}
		dispatches++
		return raw("ok"), nil
	})
	e, task := hostToolTask(t, Config{Runner: runner, Policy: core.AuthorizeFunc(askForWriteForTest), Mode: core.WorkspaceWrite, Toolset: toolset.Only("write_file")})
	scope, err := e.Policy().Set(ctx, "one", core.WorkspaceWrite)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Tools().Call(ctx, task, writeForEffectTest(), Key("write"))
	if err != nil || result.State != "Pending" || len(bucketRows[grantRow](t, e, "grants")) != 0 {
		t.Fatal(result, err)
	}
	if row, err := read[callRow](ctx, e, "tool_calls", result.CallID); err != nil || row.EffectState != "" {
		t.Fatal(row, err)
	}
	choice := Resolution{ApprovalID: result.ApprovalID, Choice: core.AllowOnce}
	for range 2 {
		receipt, err := e.Approvals().Resolve(ctx, choice, Expect(1), Key("approve"))
		if err != nil || receipt.State != "Approved" {
			t.Fatal(receipt, err)
		}
	}
	grant := bucketRows[grantRow](t, e, "grants")[0]
	if grant.PolicyID != scope.ID || grant.ApprovalID != result.ApprovalID || dispatches != 1 {
		t.Fatal(grant, dispatches)
	}
	row, err := read[callRow](ctx, e, "tool_calls", result.CallID)
	if err != nil || len(row.Receipts) != 1 || row.Receipts[0].Outcome != "Succeeded" || row.EffectState != "Succeeded" {
		t.Fatal(row, err)
	}
	if err = e.beginDispatch(ctx, row); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("grant consumed twice: %v", err)
	}
	pending, err := e.Tools().Call(ctx, task, writeForEffectTest())
	if err != nil || pending.State != "Pending" {
		t.Fatal(pending, err)
	}
	if _, err = e.Policy().Revoke(ctx, scope.ID, "scope closed"); err != nil {
		t.Fatal(err)
	}
	if bucketRows[grantRow](t, e, "grants")[0].RevokedAt == nil {
		t.Fatal("grant still active")
	}
	choice.ApprovalID = pending.ApprovalID
	if _, err = e.Approvals().Resolve(ctx, choice, Expect(1)); !errors.Is(err, core.ErrDenied) || dispatches != 1 {
		t.Fatalf("stale policy: %v / %d", err, dispatches)
	}
	choice.Choice = core.Deny
	if _, err = e.Approvals().Resolve(ctx, choice, Expect(1)); err != nil {
		t.Fatal(err)
	}
}

type uncertainRunner struct{ dispatch, queries int }

func (r *uncertainRunner) Run(context.Context, core.ToolContext) (json.RawMessage, error) {
	r.dispatch++
	return nil, context.DeadlineExceeded
}

func (r *uncertainRunner) Reconcile(_ context.Context, id string) (core.ToolResult, error) {
	r.queries++
	return core.ToolResult{CallID: id, ActionID: id, State: "Succeeded", Data: raw("saved")}, nil
}

func TestEffectsUnknownReconcilesWithoutReplay(t *testing.T) {
	ctx := t.Context()
	runner := &uncertainRunner{}
	e, task := hostToolTask(t, Config{Runner: runner, Mode: core.WorkspaceWrite, Toolset: toolset.Only("write_file")})
	result, err := e.Tools().Call(ctx, task, writeForEffectTest(), Key("once"))
	if err != nil || result.State != "Unknown" {
		t.Fatal(result, err)
	}
	for range 2 {
		got, err := e.Actions().Reconcile(ctx, result.ActionID)
		if err != nil || got.State != "Succeeded" {
			t.Fatal(got, err)
		}
	}
	got, err := e.Tools().Call(ctx, task, writeForEffectTest(), Key("once"))
	if err != nil || got.State != "Succeeded" || got.CallID != result.CallID || runner.queries != 1 || runner.dispatch != 1 {
		t.Fatal(got, runner, err)
	}
	row, err := read[callRow](ctx, e, "tool_calls", result.CallID)
	if err != nil || len(row.Receipts) != 2 || row.EffectState != "Succeeded" {
		t.Fatal(row, err)
	}
}

func TestEffectsBackgroundJobIsolationAndConfirmation(t *testing.T) {
	ctx := t.Context()
	calls := 0
	runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		calls++
		args, _ := decodeObject(tc.Call.Args)
		if tc.Call.Tool.Name == "exec_command" {
			return raw(map[string]any{"job_id": "j1", "process_ref": "opaque-generation", "state": "Running"}), nil
		}
		if args["job_id"] != "j1" || args["process_ref"] != "opaque-generation" {
			t.Errorf("missing host-provided generation: %v", args)
		}
		if tc.Call.Tool.Name == "job_stop" {
			return raw(map[string]any{"state": "StopRequested"}), nil
		}
		if tc.Call.Tool.Name == "job_output" {
			return raw(map[string]any{"state": "Stopped", "exit_code": 42, "cursor": 12}), nil
		}
		return nil, core.ErrInvalid
	})
	e, owner := hostToolTask(t, Config{Runner: runner, Policy: core.AuthorizeFunc(permitForTest), Mode: core.FullAccess, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)})
	other := hostTaskInScope(t, e, "one")
	check := func(id, name string, args map[string]any, want string) core.ToolResult {
		t.Helper()
		result, err := e.Tools().Call(ctx, id, resourceCall(name, args))
		if err != nil || result.State != want {
			t.Fatalf("%s: %+v %v %v", name, result, result.Failure, err)
		}
		return result
	}
	launch := check(owner, "exec_command", map[string]any{"argv": []string{"build"}, "background": true}, "Succeeded")
	if bytes.Contains(launch.Data, []byte("opaque-generation")) {
		t.Fatal("exposed private process_ref")
	}
	if got, err := e.Tools().Result(ctx, launch.CallID); err != nil || !bytes.Equal(launch.Data, got.Data) {
		t.Fatal(got, err)
	}
	if err := e.store.View(ctx, func(r Reader) error {
		job, err := get[jobRow](r, "jobs", "j1")
		if err != nil {
			return err
		}
		task, err := get[taskRow](r, "tasks", owner)
		if err != nil {
			return err
		}
		for _, workspace := range []core.WorkspaceRef{{ID: "new", Version: "2"}, {NodeID: "other-node"}} {
			task.Workspace = workspace
			ok, err := e.mayUseJob(r, task, job)
			if err != nil {
				return err
			}
			if ok {
				return core.ErrConflict
			}
		}
		return nil
	}); err != nil {
		t.Fatal("job escaped workspace boundary", err)
	}
	out := check(other, "job_list", map[string]any{}, "Succeeded")
	if string(out.Data) != `{"jobs":[]}` {
		t.Fatal("other session observed jobs", string(out.Data))
	}
	check(other, "job_output", map[string]any{"job_id": "j1"}, "Denied")
	stop := map[string]any{"job_id": "j1", "reason": "done"}
	check(other, "job_stop", stop, "Denied")
	check(owner, "job_stop", stop, "Succeeded")
	if row := bucketRows[jobRow](t, e, "jobs")[0]; row.State != "StopRequested" {
		t.Fatal(row)
	}
	check(owner, "job_output", map[string]any{"job_id": "j1", "cursor": 0}, "Succeeded")
	check(owner, "job_stop", stop, "Succeeded")
	if row := bucketRows[jobRow](t, e, "jobs")[0]; row.State != "Stopped" || number(row.ExitCode) != 42 || row.OutputRef == "" || calls != 3 {
		t.Fatal(row, calls)
	}
}

type testMCPSource struct {
	testExtensions
	tools  []MCPTool
	called int
}

func (s *testMCPSource) DiscoverTools(_ context.Context, server string) ([]MCPTool, error) {
	if server != "s" {
		return nil, core.ErrInvalid
	}
	return s.tools, nil
}

func (s *testMCPSource) CallTool(_ context.Context, server string, tc core.ToolContext) (json.RawMessage, error) {
	if server != "s" || tc.ActionID == "" || tc.Call.Tool.Name != "lookup" || tc.Call.Tool.Version != "1" {
		return nil, core.ErrInvalid
	}
	s.called++
	return raw("answer"), nil
}

func TestEffectsDynamicMCPBindsOneTaskAndPinsSchema(t *testing.T) {
	ctx := t.Context()
	def := core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Look up product", Schema: raw(map[string]any{"type": "object", "additionalProperties": false})}
	write := def
	write.Ref.Name = "change"
	source := &testMCPSource{tools: []MCPTool{{Definition: def, ReadOnly: true}, {Definition: write}}}
	e, task := hostToolTask(t, Config{Mode: core.ReadOnly, Policy: core.AuthorizeFunc(permitForTest), Extensions: source, Toolset: toolset.Of(toolset.Discovery, toolset.Delegation)})
	defs, err := e.DiscoverMCP(ctx, task, "s")
	if err != nil || len(defs) != 1 || !isMCP(defs[0].Ref) {
		t.Fatal(defs, err)
	}
	ref := defs[0].Ref
	call := core.ToolCall{Tool: ref, Args: raw(map[string]any{})}
	if _, err = e.Tools().Call(ctx, task, call); !errors.Is(err, core.ErrDenied) {
		t.Fatal("MCP loaded implicitly", err)
	}
	search, err := e.Tools().Search(ctx, task, "product")
	if err != nil || len(search) != 1 || search[0].Ref != ref {
		t.Fatal(search, err)
	}
	if _, err = e.Tools().Load(ctx, hostTaskInScope(t, e, "one"), ref); !errors.Is(err, core.ErrDenied) {
		t.Fatal("MCP leaked across sessions", err)
	}
	if _, err = e.Tools().Load(ctx, task, ref); err != nil {
		t.Fatal(err)
	}
	child, err := e.Agents().Spawn(ctx, task, SpawnOptions{Task: "review"})
	if err != nil {
		t.Fatal("discovering MCP must not block default delegation", err)
	}
	delegated, err := read[taskRow](ctx, e, "tasks", child.TaskID)
	if err != nil || hasRef(delegated.Tools, ref) || hasRef(delegated.Loaded, ref) {
		t.Fatal("task-scoped binding leaked into child", delegated, err)
	}
	if _, err = e.Tools().Load(ctx, child.TaskID, ref); !errors.Is(err, core.ErrDenied) {
		t.Fatal("child loaded parent MCP binding", err)
	}
	result, err := e.Tools().Call(ctx, task, call)
	if err != nil || result.State != "Succeeded" || source.called != 1 {
		t.Fatal(result, err)
	}
	source.tools[0].Definition.Schema = raw(map[string]any{"type": "object", "additionalProperties": true})
	live, err := e.Tools().List(ctx, task)
	if err != nil || slices.ContainsFunc(live, func(d core.ToolDef) bool { return d.Ref == ref }) {
		t.Fatal(live, err)
	}
	result, err = e.Tools().Call(ctx, task, call)
	if err != nil || result.State != "Denied" || source.called != 1 {
		t.Fatal("schema change reused prior grant", result, err)
	}
	updated, err := e.DiscoverMCP(ctx, task, "s")
	if err != nil || len(updated) != 1 || updated[0].Ref == ref {
		t.Fatal(updated, err)
	}
}

func TestEffectsConnectionAndSkillMetadata(t *testing.T) {
	ctx := t.Context()
	source := &testExtensions{items: []Skill{{Name: "project/build", Version: "1", Body: "build it"}}}
	e, task := resourceEngine(t, Config{Extensions: source, Nodes: &testNodeConnector{}})
	if _, err := e.Extensions().LoadSkill(ctx, task.ID, "project/build"); err != nil {
		t.Fatal(err)
	}
	if skills := bucketRows[skillRecord](t, e, "skills"); len(skills) != 1 || skills[0].Digest != digest([]byte("build it")) {
		t.Fatal(skills)
	}
	value, err := e.resourceTool(ctx, task, resourceCall("skill_load", map[string]any{"name": "project/build", "args": map[string]any{"path": "untrusted"}}))
	if err != nil || !bytes.Contains(value, []byte("untrusted")) {
		t.Fatal(err, string(value))
	}
	loaded, err := read[taskRow](ctx, e, "tasks", task.ID)
	if err != nil || len(loaded.Skills) != 1 || loaded.Skills[0].Body != "build it" {
		t.Fatal(loaded, err)
	}
	cfg := NodeConfig{Name: "remote", Endpoint: "ssh://build?token=x", CredentialRef: "host"}
	if _, err := e.Nodes().Connect(ctx, cfg); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	cfg.Endpoint = "ssh://build"
	for range 2 {
		if _, err := e.Nodes().Connect(ctx, cfg, Key("connect")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Nodes().Disconnect(ctx, "node"); err != nil {
		t.Fatal(err)
	}
	nodes, err := e.Nodes().List(ctx, Page{})
	if err != nil || len(nodes.Items) != 1 || nodes.Items[0].State != "Disconnected" {
		t.Fatal(nodes, err)
	}
}

func TestEffectsMemoryExpiryRemovesHistoryAndSources(t *testing.T) {
	ctx := t.Context()
	e, id := hostToolTask(t, Config{Mode: core.AutoApprove, Toolset: toolset.Of(toolset.MemoryRead, toolset.MemoryWrite)})
	task, err := read[taskRow](ctx, e, "tasks", id)
	if err != nil {
		t.Fatal(err)
	}
	svc := memoryService{e}
	save := func(retention string) (memoryRow, error) {
		return svc.save(ctx, memoryRow{Memory: Memory{Scope: task.Scope, Text: "private"}, Sources: []string{"test"}, TaskID: task.ID, SessionID: task.SessionID, Retention: retention}, nil)
	}
	for _, bad := range []string{"0s", "-1h", "invalid"} {
		if _, err := save(bad); !errors.Is(err, core.ErrInvalid) {
			t.Fatal(bad, err)
		}
	}
	short, err := save("30m")
	if err != nil || short.ExpiresAt == nil {
		t.Fatal(short, err)
	}
	if err = e.update(ctx, func(tx Transaction) error {
		past := now().Add(-time.Hour)
		short.Version++
		short.ExpiresAt = &past
		short.Text = "updated"
		return put(tx, "memory", short.ID, short)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.resourceTool(ctx, task, resourceCall("memory_read", map[string]any{"memory_id": short.ID, "purpose": "test"})); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("expired memory visible", err)
	}
	if active := bucketRows[memoryRow](t, e, "memory"); len(active) != 0 {
		t.Fatal("expired memory retained", active)
	}
	if forgotten := bucketRows[resourceOwner](t, e, "forgotten_memory"); len(forgotten) != 1 {
		t.Fatal("missing forgotten marker", forgotten)
	}
	if n, err := e.PurgeExpiredMemory(ctx); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	expiry := now().Add(time.Hour).Format(time.RFC3339)
	if timed, err := save(expiry); err != nil || timed.ExpiresAt.Format(time.RFC3339) != expiry {
		t.Fatal(timed, err)
	}
	local, err := save("session")
	if err != nil || !local.visible(task) {
		t.Fatal(local, err)
	}
	other := task
	other.ID = "other"
	tied, err := save("task")
	if err != nil || tied.visible(other) || !local.visible(other) {
		t.Fatal(tied, local, err)
	}
	other.SessionID = "different"
	if local.visible(other) {
		t.Fatal("session memory escaped its session")
	}
}

func TestEffectsNonBlockingQuestionNotifiesAndContinues(t *testing.T) {
	ctx := integrationContext(t)
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		if last := r.Messages[len(r.Messages)-1]; last.Role == "tool" {
			return core.Reply{Text: last.Text}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{callForTest("notify", "ask_user", string(raw(map[string]any{"question": "Review later?", "blocking": false})))}}, nil
	})
	e := mustOpen(t, Config{Model: model, Toolset: toolset.Of(toolset.Questions)})
	done, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, "continue")
	if err != nil || done.State != "Succeeded" || done.WaitReason != "" || !bytes.Contains([]byte(done.Text), []byte("Notified")) {
		t.Fatal(done, err)
	}
	events, err := list[Event](ctx, e, "events:"+done.RunID)
	if err != nil || !slices.ContainsFunc(events, func(ev Event) bool { return ev.Kind == "input.notified" }) {
		t.Fatal(events, err)
	}
}

func TestEffectsMCPFromChat(t *testing.T) {
	source := &testMCPSource{tools: []MCPTool{{Definition: core.ToolDef{Ref: core.ToolRef{Name: "lookup", Version: "1"}, Description: "Lookup product", Schema: raw(map[string]any{"type": "object"})}, ReadOnly: true}}}
	step := 0
	var ref core.ToolRef
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		step++
		last := r.Messages[len(r.Messages)-1].Text
		switch step {
		case 1:
			if len(r.Tools) != 1 || r.Tools[0].Ref.Name != "tool_search" {
				return core.Reply{}, core.ErrConflict
			}
			return core.Reply{Calls: []core.ProposedCall{callForTest("query", "tool_search", string(raw(map[string]any{"query": "product"})))}}, nil
		case 2:
			var response struct{ Candidates []core.ToolRef }
			if decode([]byte(last), &response) != nil || len(response.Candidates) != 1 || len(r.Tools) != 1 {
				return core.Reply{}, core.ErrConflict
			}
			ref = response.Candidates[0]
			selectRef := map[string]any{"select": map[string]any{"name": ref.Name, "version": ref.Version}}
			return core.Reply{Calls: []core.ProposedCall{callForTest("load", "tool_search", string(raw(selectRef)))}}, nil
		case 3:
			if !slices.ContainsFunc(r.Tools, func(d core.ToolDef) bool { return d.Ref == ref }) {
				return core.Reply{}, core.ErrConflict
			}
			return core.Reply{Calls: []core.ProposedCall{{CallID: "dispatch", Tool: ref, Args: raw(map[string]any{})}}}, nil
		default:
			if last != string(raw("answer")) {
				return core.Reply{}, core.ErrConflict
			}
			return core.Reply{Text: "done"}, nil
		}
	})
	e, err := New(model, WithExtensions(source, "s"), WithToolset(toolset.Of(toolset.Discovery)), WithPolicy(core.AuthorizeFunc(permitForTest)))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s := mustCreate(t, e, SessionConfig{Scope: "one"})
	done, err := s.Chat(integrationContext(t), "find a product")
	if err != nil || done.Text != "done" || source.called != 1 {
		t.Fatal(done, err, step)
	}
}

func TestEffectsRoleModelsFilterEveryCapability(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{ModelID: "mock/demo", Toolset: toolset.Of(toolset.Delegation)})
	s := mustCreate(t, e, SessionConfig{})
	task := taskRow{SessionID: s.ID, ModelID: s.ModelID}
	for _, tt := range []struct {
		required []string
		count    int
	}{
		{[]string{"tools", "stream"}, 1},
		{[]string{"tools", "vision"}, 0},
		{[]string{"unsupported"}, 0},
	} {
		call := resourceCall("agent_models", map[string]any{"role": "default", "requires": tt.required})
		data, err := e.agentTool(ctx, task, call, "query")
		var ids []string
		if err != nil || decode(data, &ids) != nil || len(ids) != tt.count {
			t.Fatal(tt, err, string(data))
		}
	}
}

func TestEffectsRecoveryRevokesUnusedGrant(t *testing.T) {
	ctx := integrationContext(t)
	store := newRestartStore()
	writes := 0
	cfg := Config{Store: store, Mode: core.WorkspaceWrite, Toolset: toolset.Only("write_file"), Policy: core.AuthorizeFunc(askForWriteForTest),
		Runner: core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) { writes++; return raw("ok"), nil }),
		Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			if req.Messages[len(req.Messages)-1].Role == "tool" {
				return core.Reply{Text: "done"}, nil
			}
			return core.Reply{Calls: []core.ProposedCall{callForTest("write", "write_file", `{"path":"test","content":"ok"}`)}}, nil
		}),
	}
	e := mustOpen(t, cfg)
	done, err := mustCreate(t, e, SessionConfig{}).Chat(ctx, "write")
	if err != nil || done.ApprovalID == "" {
		t.Fatal(done, err)
	}
	resolution := Resolution{ApprovalID: done.ApprovalID, Choice: core.AllowOnce}
	receipt, err := e.Approvals().Resolve(ctx, resolution, Key("approve"), Expect(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Runs().Wait(ctx, done.RunID); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Store = store.first(t, func(r Reader) bool {
		c, err := get[callRow](r, "tool_calls", receipt.CallID)
		return err == nil && c.EffectState == "Prepared"
	})
	recovered := mustOpen(t, cfg)
	res, err := recovered.Runs().Wait(ctx, done.RunID)
	if err != nil || res.State != "Unknown" {
		t.Fatal(res, err)
	}
	if _, err = recovered.Approvals().Resolve(ctx, resolution, Key("approve"), Expect(1)); err != nil {
		t.Fatal(err)
	}
	grants := bucketRows[grantRow](t, recovered, "grants")
	if len(grants) != 1 || grants[0].RevokedAt == nil || grants[0].Used != 0 || writes != 1 {
		t.Fatal(grants, writes)
	}
}
