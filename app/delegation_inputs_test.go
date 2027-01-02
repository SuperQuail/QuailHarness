package app

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestDelegationFileHintsAndReadOnly(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Root: t.TempDir(), Model: core.ModelFunc(calls.generate), Mode: core.WorkspaceWrite,
		Toolset: toolset.Editor().With(toolset.Delegation, toolset.ArtifactRead, toolset.ChildReport)})
	run, parent := startAgentRun(t, ctx, e, calls)
	var spawn core.ToolDef
	for _, def := range parent.req.Tools {
		if def.Ref.Name == "agent_spawn" {
			spawn = def
		}
	}
	for _, file := range []string{"", " ", ".", "..", "../a", `a\..\b`, "src/../../b", "/etc/hosts", `C:\temp\test`, `\\server\share`, `\windows`, "x:stream", "a\x00b", "a\nb"} {
		in := SpawnOptions{Task: "inspect", Files: []string{file}, Isolation: "read_only"}
		args := raw(map[string]any{"task": in.Task, "files": in.Files, "isolation": in.Isolation})
		if err := ValidateToolArgs(spawn, args); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("accepted model hint %q: %v", file, err)
		}
		if _, err := e.Agents().Spawn(ctx, run.TaskID, in); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("accepted host hint %q: %v", file, err)
		}
	}
	if _, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "write", Isolation: "isolated"}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("isolated write fell back to shared workspace: %v", err)
	}
	if err := ValidateToolArgs(spawn, []byte(`{"task":"write","isolation":"isolated"}`)); err == nil {
		t.Fatal("offered isolation without worktrees")
	}
	allowed, err := e.Publish(ctx, run.TaskID, "input.txt", []byte("available"))
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := e.Publish(ctx, run.TaskID, "secret.txt", []byte("must remain hidden"))
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"does-not-exist.go", `src\a.go`, hidden.ID}
	in := SpawnOptions{Task: "inspect", ArtifactRefs: []string{allowed.Ref}, Files: files, Isolation: "read_only"}
	approval := approvalHostSpawnCall("default", in)
	if !strings.Contains(string(approval.Args), `"files":`+string(raw(files))) || !strings.Contains(string(approval.Args), `"artifact_refs":`+string(raw(in.ArtifactRefs))) {
		t.Fatal("missing delegation inputs in host evidence", string(approval.Args))
	}
	call := resourceCall("agent_spawn", map[string]any{"task": in.Task, "artifact_refs": in.ArtifactRefs, "files": files, "isolation": in.Isolation})
	result, err := e.Tools().Call(ctx, run.TaskID, call)
	if err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	child := calls.next(t, ctx, true)
	for _, def := range child.req.Tools {
		if WriteTool(def.Ref.Name) {
			t.Fatalf("read_only child has %s", def.Ref.Name)
		}
	}
	_, details, ok := strings.Cut(child.req.Messages[0].Text, "\n")
	var hints map[string][]string
	if !ok || json.Unmarshal([]byte(details), &hints) != nil || !slices.Equal(hints["files"], files) || !slices.Equal(hints["artifact_refs"], in.ArtifactRefs) || len(hints) != 2 {
		t.Fatal("unexpected child input", child.req.Messages[0].Text)
	}
	children, err := e.Agents().List(ctx, run.TaskID)
	if err != nil || len(children) != 1 {
		t.Fatal(children, err)
	}
	c := children[0]
	task, err := read[taskRow](ctx, e, "tasks", c.TaskID)
	if err != nil || task.Mode != core.ReadOnly || !slices.Equal(task.Refs, in.ArtifactRefs) {
		t.Fatal(task, err)
	}
	artifacts := artifactsService{e}
	if _, _, err = artifacts.readArtifact(ctx, &task, hidden.Ref, 0); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("a file hint granted artifact access: %v", err)
	}
	if _, _, err = artifacts.readArtifact(ctx, &task, allowed.Ref, 0); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{hidden.Ref, allowed.Ref} {
		follow := resourceCall("agent_send", map[string]any{"instance_id": c.ID, "text": "follow up", "artifact_refs": []string{ref}})
		_, err = e.agentTool(ctx, taskRow{Children: []string{c.ID}}, follow, "send/"+ref)
		if ref == hidden.Ref && !errors.Is(err, core.ErrDenied) || ref == allowed.Ref && err != nil {
			t.Fatal(ref, err)
		}
	}
	child.answer <- core.Reply{Text: "draft"}
	next := calls.next(t, ctx, true)
	if !strings.Contains(string(raw(next.req.Messages)), allowed.Ref) || strings.Contains(string(raw(next.req.Messages)), hidden.Ref) {
		t.Fatal(next.req.Messages)
	}
	next.answer <- core.Reply{Text: "checked"}
	finishAgentRun(t, ctx, e, calls, run, parent, "checked", "Succeeded")
}

func TestAgentWaitTimeoutRetainsCursor(t *testing.T) {
	ctx, e, calls := openAgentTests(t)
	run, parent := startAgentRun(t, ctx, e, calls)
	child, err := e.Agents().Spawn(ctx, run.TaskID, SpawnOptions{Task: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	work := calls.next(t, ctx, true)
	wait := func(ms int) map[string]any {
		t.Helper()
		call := resourceCall("agent_wait", map[string]any{"instance_ids": []string{child.ID}, "cursor": 1, "timeout_ms": ms})
		result, err := e.Tools().Call(ctx, run.TaskID, call)
		var event map[string]any
		if err != nil || result.State != "Succeeded" || json.Unmarshal(result.Data, &event) != nil {
			t.Fatal(result, err)
		}
		return event
	}
	if event := wait(5); event["timeout"] != true || event["cursor"] != float64(1) || event["state"] != nil || event["report"] != nil {
		t.Fatal(event)
	}
	if result, err := e.Agents().Result(ctx, child.ID); !errors.Is(err, core.ErrBusy) || result.State != "Running" {
		t.Fatal("wait cancelled the child", result, err)
	}
	work.answer <- core.Reply{Text: "done"}
	if event := wait(5000); event["kind"] != "agent.finished" || event["state"] != "Succeeded" || event["report"] == nil {
		t.Fatal(event)
	}
	finishAgentRun(t, ctx, e, calls, run, parent, "done", "Succeeded")
}
