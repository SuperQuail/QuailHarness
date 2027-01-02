package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func parseChildReport(b []byte) ChildReport {
	var x struct {
		ChildReport
		Summary      string
		Verification struct {
			Ran    []string
			NotRun []string `json:"not_run"`
		}
		Questions []string `json:"open_questions"`
	}
	if err := core.UnmarshalJSONBlock(string(b), &x); err != nil {
		return ChildReport{}
	}
	report := x.ChildReport
	if x.Summary != "" {
		report.Conclusion = x.Summary
	}
	if x.Verification.Ran != nil {
		report.Ran = x.Verification.Ran
	}
	if x.Verification.NotRun != nil {
		report.NotRun = x.Verification.NotRun
	}
	if x.Questions != nil {
		report.Questions = x.Questions
	}
	return report
}

func (e *Engine) route(ctx context.Context, t taskRow, c callRow) (json.RawMessage, error) {
	call := c.Call
	name := call.Tool.Name
	if e.gitTool(call.Tool) {
		return e.routeGit(ctx, t, call)
	}
	if spec, ok := appTools[name]; ok {
		if call.Tool != spec.def.Ref {
			return nil, core.ErrDenied
		}
		return spec.run(e, ctx, t, c)
	}
	if h := e.handlers[call.Tool]; h != nil {
		return h(ctx, slices.Clone(call.Args))
	}
	switch {
	case name == "result_read":
		return e.readToolResult(ctx, t, call.Args)
	case isMCP(call.Tool):
		return e.callMCP(ctx, t, c)
	case name == "job_list" || name == "job_output" || name == "job_stop" || name == "job_input":
		return e.jobTool(ctx, t, c)
	case name == "skill_list" || name == "skill_search" || name == "skill_load":
		return e.resourceTool(ctx, t, call)
	case name == "tool_search":
		var input struct {
			Query  string
			Select *core.ToolRef
		}
		if err := decode(call.Args, &input); err != nil {
			return nil, core.ErrInvalid
		}
		if input.Select != nil {
			v, err := e.Tools().Load(ctx, t.ID, *input.Select)
			return raw(v), err
		}
		v, err := e.Tools().Search(ctx, t.ID, input.Query)
		return core.ToolCandidates(v), err
	}
	if name == "apply_patch" {
		var args map[string]json.RawMessage
		if decode(call.Args, &args) != nil {
			return nil, core.ErrInvalid
		}
		if value, ok := args["patch_ref"]; ok {
			var ref string
			if decode(value, &ref) != nil {
				return nil, core.ErrInvalid
			}
			if t.InstanceID != "" && !slices.Contains(t.Refs, ref) {
				return nil, core.ErrDenied
			}
			_, b, err := (artifactsService{e}).readArtifact(ctx, &t, ref, 0)
			if err != nil {
				return nil, err
			}
			delete(args, "patch_ref")
			args["patch"] = raw(string(b))
			call.Args = raw(args)
		}
	}
	if e.cfg.Runner != nil {
		mode, err := e.effectiveMode(ctx, t)
		if err != nil {
			return nil, err
		}
		tc := t.toolContext(e.cfg.Root, mode, call, c.Result.ActionID)
		tc.CallID = c.Result.CallID
		tc.AutomaticRead = c.AutomaticRead
		if c.CommandBinding.File.Path != "" {
			return e.readApproved(ctx, t, c, tc)
		}
		if _, localRunner := e.cfg.Runner.(*local.Runner); localRunner && core.WriteTool(name) && name != "job_input" && name != "job_stop" {
			ctx = e.localDispatch(ctx, t, c, tc)
		}
		allowBackground := false
		if name == "exec_command" {
			if !e.commandsAvailable(mode) || t.requiresReview(mode) && c.ReviewID == "" {
				return nil, core.ErrDenied
			}
			var input jobRequest
			if decode(call.Args, &input) != nil {
				return nil, core.ErrInvalid
			}
			allowBackground = e.canManageJobs(t, input.TTY)
			if (input.Background || input.TTY) && !allowBackground {
				return nil, core.ErrDenied
			}
			tc.PublishOutput = func(name string, data []byte) (string, error) {
				a, err := e.Publish(e.ctx, t.ID, name, data)
				return a.Ref, err
			}
			return e.runCommand(ctx, c, tc, allowBackground)
		}
		return core.RunBuiltin(ctx, e.cfg.Runner, tc, false)
	}
	if core.ManagedTool(name) || name == "exec_command" {
		return nil, core.ErrUnsupported
	}
	if c.AutomaticRead {
		return core.RunAutomaticRead(ctx, e.cfg.Root, e.workspace, call)
	}
	return core.RunLocalTool(ctx, e.cfg.Root, e.workspace, call)
}

// Commit the pending question before publishing the input event. Recovery can
// read the same call ID without issuing another question.
func (e *Engine) requestInput(ctx context.Context, t taskRow, c *callRow) error {
	var request struct{ Blocking *bool }
	if err := decode(c.Call.Args, &request); err != nil {
		return core.ErrInvalid
	}
	blocking := request.Blocking == nil || *request.Blocking
	return e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return err
		}
		cur, err := get[taskRow](tx, "tasks", t.ID)
		if err != nil {
			return err
		}
		if r.State != "Running" || terminal(cur.State) || cur.Cancel || staleInstruction(ctx, cur) || blocking && r.QuestionID != "" {
			return core.ErrBusy
		}
		// Waiting for an answer has no running executor to join on stop.
		if err := endApprovalExecution(tx, cur, c.Result.CallID); err != nil {
			return err
		}
		if !blocking {
			c.Result.State = "Succeeded"
			c.Result.Data = raw(map[string]any{"state": "Notified"})
			if err = put(tx, "tool_calls", c.Result.CallID, c); err != nil {
				return err
			}
			if err = emit(tx, &r, Event{Kind: "input.notified", TaskID: t.ID, InstanceID: t.InstanceID, Data: c.Call.Args}); err != nil {
				return err
			}
			return emit(tx, &r, Event{Kind: "tool.finished", TaskID: t.ID, InstanceID: t.InstanceID, Data: raw(c.Result.CallID)})
		}
		c.Result.State = "Pending"
		r.QuestionID = c.Result.CallID
		if err = put(tx, "tool_calls", r.QuestionID, c); err != nil {
			return err
		}
		r.WaitReason = "input"
		r.Version++
		r.Result.Reason = string(c.Call.Args)
		return emit(tx, &r, Event{Kind: "input.requested", TaskID: t.ID, InstanceID: t.InstanceID, Data: c.Call.Args})
	})
}

func resolveQuestion(tx Transaction, r *runRow, taskID, answer string) error {
	if r.QuestionID == "" {
		return nil
	}
	c, err := get[callRow](tx, "tool_calls", r.QuestionID)
	if err != nil {
		return err
	}
	if taskID != "" && taskID != c.TaskID {
		return nil
	}
	if c.RunID != r.ID || c.Call.Tool.Name != "ask_user" || c.Result.State != "Pending" {
		return core.ErrConflict
	}
	if answer == "" {
		c.Result.State = "Cancelled"
		r.Version++
	} else {
		c.Result.State = "Succeeded"
		c.Result.Data = raw(map[string]string{"answer": answer})
	}
	if err = put(tx, "tool_calls", r.QuestionID, c); err != nil {
		return err
	}
	r.QuestionID = ""
	if r.WaitReason == "input" {
		r.WaitReason = ""
		r.Result.Reason = ""
		if r.ApprovalID != "" {
			r.WaitReason = "approval"
		}
	}
	return emit(tx, r, Event{Kind: "tool.finished", TaskID: c.TaskID, Data: raw(c.Result.CallID)})
}

func childIdentityFields(c Child) map[string]string {
	fields := map[string]string{"instance_id": c.ID, "task_id": c.TaskID}
	if c.Workspace.ID != "" {
		fields["workspace_id"] = c.Workspace.ID
	}
	if strings.HasPrefix(c.BaseCommit, "snapshot:") {
		fields["base_snapshot"] = c.BaseCommit
	} else if c.BaseCommit != "" {
		fields["base_commit"] = c.BaseCommit
	}
	return fields
}

func (e *Engine) agentTool(ctx context.Context, t taskRow, call core.ToolCall, key string) (json.RawMessage, error) {
	var x struct {
		Role, Task, Text, State, Reason, Target string
		Isolation                               string
		ArtifactRefs                            []string `json:"artifact_refs"`
		Files                                   []string
		Requires                                []string
		InstanceID                              string   `json:"instance_id"`
		IDs                                     []string `json:"instance_ids"`
		Cursor                                  int64
		TimeoutMS                               int64  `json:"timeout_ms"`
		TaskVersion                             int64  `json:"task_version"`
		PacketRef                               string `json:"packet_ref"`
	}
	if err := decode(call.Args, &x); err != nil {
		return nil, core.ErrInvalid
	}
	a := agentsService{e}
	if call.Tool.Name == "agent_progress" {
		v, err := a.progress(ctx, t, x.Text, key)
		return raw(v), err
	}
	if call.Tool.Name == "agent_result" {
		if t.InstanceID == "" {
			return nil, core.ErrDenied
		}
		ctx = context.WithValue(ctx, childIdentity{}, t.InstanceID)
		r, err := a.SubmitResult(ctx, parseChildReport(call.Args), Key(key))
		return raw(r), err
	}
	if t.InstanceID != "" && (t.Depth >= e.cfg.MaxDepth || !containsTool(t.Tools, "agent_spawn")) {
		return nil, core.ErrDenied
	}
	ids := slices.Clone(x.IDs)
	if x.InstanceID != "" {
		ids = append(ids, x.InstanceID)
	}
	if x.Target != "" {
		ids = append(ids, x.Target)
	}
	for _, id := range ids {
		if !slices.Contains(t.Children, id) {
			return nil, core.ErrDenied
		}
	}
	switch call.Tool.Name {
	case "agent_spawn":
		c, err := a.spawn(ctx, t.ID, x.Role, SpawnOptions{Task: x.Task, ArtifactRefs: x.ArtifactRefs, Files: x.Files, Isolation: x.Isolation}, false, Key("child/"+key))
		return raw(childIdentityFields(c)), err
	case "agent_list":
		children, err := a.List(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		var out []map[string]string
		for _, c := range children {
			if x.State == "" || x.State == c.State {
				fields := childIdentityFields(c)
				fields["state"] = c.State
				out = append(out, fields)
			}
		}
		return raw(out), nil
	case "agent_send":
		body := x.Text
		if len(x.ArtifactRefs) > 0 {
			child, err := read[childRow](ctx, e, "instances", x.InstanceID)
			if err != nil {
				return nil, err
			}
			for _, ref := range x.ArtifactRefs {
				if !slices.Contains(child.Options.ArtifactRefs, ref) {
					return nil, core.ErrDenied
				}
			}
			x.Text += "\n" + string(raw(map[string]any{"artifact_refs": x.ArtifactRefs}))
		}
		v, err := a.send(ctx, t.ID, x.InstanceID, x.Text, body, Key(key))
		return raw(v), err
	case "agent_interrupt":
		v, err := a.interrupt(ctx, t.ID, x.InstanceID, x.Reason, Key(key))
		return raw(v), err
	case "agent_handoff":
		v, err := a.Handoff(ctx, Transfer{TaskID: t.ID, TargetID: x.Target, PacketRef: x.PacketRef}, Key(key), Expect(x.TaskVersion))
		return raw(v), err
	case "agent_models":
		s, err := read[sessionRow](ctx, e, "sessions", t.SessionID)
		if err != nil {
			return nil, err
		}
		p, err := findRole(s, "", x.Role)
		if err != nil {
			return nil, err
		}
		if p.ModelID == "" {
			p.ModelID = t.ModelID
		}
		if len(x.Requires) > 0 {
			match, err := e.modelMeets(ctx, p.ModelID, x.Requires)
			if err != nil {
				return nil, err
			}
			if !match {
				return raw([]string{}), nil
			}
		}
		return raw([]string{p.ModelID}), nil
	case "agent_wait":
		if len(x.IDs) == 0 {
			return nil, core.ErrInvalid
		}
		ctx, stop := e.watchInstruction(ctx, t)
		defer stop()
		if x.TimeoutMS <= 0 {
			x.TimeoutMS = 30000
		}
		wctx, cancel := context.WithTimeout(ctx, time.Duration(min(x.TimeoutMS, 300000))*time.Millisecond)
		defer cancel()
		event, err := a.WaitNext(wctx, ChildWatch{IDs: x.IDs, After: x.Cursor})
		if errors.Is(context.Cause(ctx), errSuperseded) {
			return raw(map[string]any{"superseded": true, "cursor": x.Cursor}), nil
		}
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return raw(map[string]any{"timeout": true, "cursor": x.Cursor}), nil
		}
		if err != nil {
			return nil, err
		}
		out := map[string]any{"instance_id": event.InstanceID, "cursor": max(x.Cursor, event.Seq), "kind": event.Kind}
		if event.Kind == "agent.finished" {
			// Pure read: delivery flags are only persisted together with the
			// parent's frame checkpoint, so a crash here cannot lose a report.
			child, err := read[childRow](ctx, e, "instances", event.InstanceID)
			if err != nil {
				return nil, err
			}
			if child.ID != event.InstanceID || child.TaskID != event.TaskID || child.ParentID != t.ID || child.RunID != t.RunID || child.validateResult() != nil {
				return nil, core.ErrConflict
			}
			r := child.Result
			out["state"] = r.State
			if r.Reason != "" {
				out["reason"] = r.Reason
			}
			if r.Next != "" {
				out["next"] = r.Next
			}
			already := false
			if snap, ok := ctx.Value(frameDeliveredKey{}).(map[string]bool); ok && snap != nil {
				already = snap[child.ID]
			} else if frame, err := read[executionFrame](ctx, e, "frames", t.ID); err == nil {
				already = frame.Delivered[child.ID]
			} else if !errors.Is(err, core.ErrNotFound) {
				return nil, err
			}
			if !already {
				out["report"] = map[string]any{"conclusion": r.Report.Conclusion, "evidence": r.Report.Evidence, "artifacts": r.Report.Artifacts, "verification": map[string]any{"ran": r.Report.Ran, "not_run": r.Report.NotRun}, "blockers": r.Report.Blockers, "changes": r.Report.Changes, "open_questions": r.Report.Questions}
			} else {
				out["already_delivered"] = true
			}
		} else if event.Kind != "agent.progress" && event.Kind != "agent.message" {
			out["data"] = event.Data
		}
		return raw(out), nil
	}
	return nil, core.ErrUnsupported
}

// A role binds one model. Requirements can filter it out, but must never
// select a different model or reveal other providers' catalogs.
func (e *Engine) modelMeets(ctx context.Context, id string, requires []string) (bool, error) {
	model, err := e.resolveModel(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	caps := map[string]bool{}
	normalize := func(v string) string {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "image" {
			return "vision"
		}
		return v
	}
	var declared []string
	if host, ok := model.(interface{ Capabilities() []string }); ok {
		declared = host.Capabilities()
	} else {
		info, err := e.Models().Get(ctx, id)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return false, err
		}
		declared = info.Capabilities
	}
	for _, capability := range declared {
		caps[normalize(capability)] = true
	}
	if _, ok := model.(core.StreamingModel); ok {
		caps["stream"] = true
	}
	if v, ok := model.(interface{ SupportsVision() bool }); ok {
		caps["vision"] = v.SupportsVision()
	}
	if v, ok := model.(interface{ SupportsTools() bool }); ok {
		caps["tools"] = v.SupportsTools()
	}
	for _, name := range requires {
		if key := normalize(name); key == "" || !caps[key] {
			return false, nil
		}
	}
	return true, nil
}
