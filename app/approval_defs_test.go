package app

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	reviewpkg "github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

const approvalAgentSpawnWhen = "REVIEW_SPECIAL_WHEN_SENTINEL"

func agentSpawnRoleEnum(t *testing.T, schema json.RawMessage) []string {
	t.Helper()
	var parsed struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema, &parsed); err != nil {
		t.Fatalf("parse agent_spawn schema: %v", err)
	}
	return parsed.Properties["role"].Enum
}

func approvalAgentSpawnStaticDef(t *testing.T) core.ToolDef {
	t.Helper()
	def, ok := BuiltinTool("agent_spawn")
	if !ok {
		t.Fatal("missing builtin agent_spawn")
	}
	return def
}

// approvalAgentSpawnEvidenceMatchesAvailable checks that the reviewer saw the
// same agent_spawn definition that available() gives the model.
func approvalAgentSpawnEvidenceMatchesAvailable(t *testing.T, e *Engine, taskID string, reviewer *approvalScriptModel) {
	t.Helper()
	defs, err := e.Tools().List(t.Context(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(defs, func(d core.ToolDef) bool { return d.Ref.Name == "agent_spawn" })
	if idx < 0 {
		t.Fatalf("available() did not offer agent_spawn: %+v", defs)
	}
	visible := defs[idx]
	wantEnum := []string{"default", "special"}
	if got := agentSpawnRoleEnum(t, visible.Schema); !slices.Equal(got, wantEnum) {
		t.Fatalf("available() role enum = %v, want %v", got, wantEnum)
	}
	for _, want := range []string{"\ndefault: " + defaultWhen, "\nspecial: " + approvalAgentSpawnWhen} {
		if !strings.Contains(visible.Description, want) {
			t.Fatalf("available() agent_spawn description lacks %q:\n%s", want, visible.Description)
		}
	}
	if reviewer.count() == 0 {
		t.Fatal("reviewer was not called")
	}
	var ev reviewpkg.Evidence
	if err = json.Unmarshal([]byte(reviewer.request(0).Messages[0].Text), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Tool.Name != "agent_spawn" {
		t.Fatalf("reviewer evidence tool = %q", ev.Tool.Name)
	}
	if ev.Tool.DescriptionTruncated || ev.Tool.SchemaTruncated {
		t.Fatalf("reviewer evidence was truncated: description=%v schema=%v", ev.Tool.DescriptionTruncated, ev.Tool.SchemaTruncated)
	}
	if ev.Tool.Description != visible.Description {
		t.Fatalf("reviewer description differs from available():\nreviewer: %q\navailable: %q", ev.Tool.Description, visible.Description)
	}
	if string(ev.Tool.Schema) != string(visible.Schema) {
		t.Fatalf("reviewer schema differs from available():\nreviewer: %s\navailable: %s", ev.Tool.Schema, visible.Schema)
	}
	if got := agentSpawnRoleEnum(t, ev.Tool.Schema); !slices.Equal(got, wantEnum) {
		t.Fatalf("reviewer role enum = %v, want %v", got, wantEnum)
	}
	if !strings.Contains(ev.Tool.Description, "\nspecial: "+approvalAgentSpawnWhen) {
		t.Fatalf("reviewer description lacks the special When text: %q", ev.Tool.Description)
	}
}

func TestApprovalReviewAgentSpawnEvidenceMatchesAvailable(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()

	t.Run("tools call", func(t *testing.T) {
		model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("delegation is in scope")}}
		runner := &approvalCountRunner{}
		e, _ := approvalReviewSetup(t, core.AutoApprove, model, runner)
		bindApprovalModel(t, e)
		s := mustCreate(t, e, SessionConfig{Scope: "review-scope", Delegates: []Delegate{{Name: "special", When: approvalAgentSpawnWhen}}})
		_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "delegate work", nil, approvalToolRef(t, "agent_spawn"))
		approvalReviewMakeMainTask(t, e, taskID)
		call := core.ToolCall{Tool: approvalToolRef(t, "agent_spawn"), Args: raw(map[string]any{"role": "special", "task": "child task"})}
		result, err := e.Tools().Call(ctx, taskID, call)
		if err != nil || result.State != "Succeeded" {
			t.Fatalf("reviewed agent_spawn = %+v, %v", result, err)
		}
		if model.count() != 1 {
			t.Fatalf("reviewer calls = %d", model.count())
		}
		approvalAgentSpawnEvidenceMatchesAvailable(t, e, taskID, model)
		base := approvalAgentSpawnStaticDef(t)
		if stored := e.defs[base.Ref]; stored.Description != base.Description || string(stored.Schema) != string(base.Schema) {
			t.Fatal("available() mutated the shared agent_spawn definition")
		}
		children, err := e.Agents().List(ctx, taskID)
		if err != nil || len(children) != 1 {
			t.Fatalf("spawned children = %+v, %v", children, err)
		}
		if _, err = e.Agents().WaitAll(ctx, []string{children[0].ID}); err != nil {
			t.Fatalf("child wait = %v", err)
		}
	})

	t.Run("host spawn", func(t *testing.T) {
		approval := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("host delegation is in scope")}}
		main := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			if isChildRequest(req) {
				return core.Reply{Text: "child report"}, nil
			}
			return core.Reply{Text: "main"}, nil
		})
		runner := &approvalCountRunner{}
		e, _ := approvalReviewEngineWithMain(t, main, approval, core.AutoApprove, runner)
		bindApprovalModel(t, e)
		s := mustCreate(t, e, SessionConfig{Scope: "review-scope", Delegates: []Delegate{{Name: "special", When: approvalAgentSpawnWhen}}})
		_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "delegate work", nil, approvalToolRef(t, "agent_spawn"))
		approvalReviewMakeMainTask(t, e, taskID)
		sess, err := read[sessionRow](ctx, e, "sessions", s.ID)
		if err != nil {
			t.Fatal(err)
		}
		special, ok := sess.Roles["special"]
		if !ok {
			t.Fatal("missing special role")
		}
		child, err := e.Agents().Spawn(ctx, taskID, SpawnOptions{ProfileID: special.ID, Task: "child task"})
		if err != nil {
			t.Fatalf("host spawn = %v", err)
		}
		if approval.count() != 1 {
			t.Fatalf("reviewer calls = %d", approval.count())
		}
		approvalAgentSpawnEvidenceMatchesAvailable(t, e, taskID, approval)
		if _, err = e.Agents().WaitAll(ctx, []string{child.ID}); err != nil {
			t.Fatalf("child wait = %v", err)
		}
	})
}

func TestApprovalReviewAgentSpawnWithoutRolesKeepsStaticEvidence(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("unused")}}
	e, _ := approvalReviewSetup(t, core.AutoApprove, model, &approvalCountRunner{})
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope", Toolset: toolset.Only("read_file")})
	_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "delegate without roles", nil, approvalToolRef(t, "agent_spawn"))
	task, err := read[taskRow](ctx, e, "tasks", taskID)
	if err != nil {
		t.Fatal(err)
	}
	defs, err := e.Tools().List(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(defs, func(d core.ToolDef) bool { return d.Ref.Name == "agent_spawn" }) {
		t.Fatalf("agent_spawn offered without roles: %+v", defs)
	}
	base := approvalAgentSpawnStaticDef(t)
	if def, offered, err := effectiveAgentSpawnDefinition(base, sessionRow{}); err != nil || offered || def.Description != base.Description || string(def.Schema) != string(base.Schema) {
		t.Fatalf("empty-session expansion = offered %v, %v, %+v", offered, err, def)
	}
	call := core.ToolCall{Tool: base.Ref, Args: raw(map[string]any{"role": "default", "task": "child task"})}
	snap, err := e.approvalSnapshotNow(ctx, task, call, base)
	if err != nil {
		t.Fatal(err)
	}
	var ev reviewpkg.Evidence
	if err = json.Unmarshal(snap.Evidence, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Tool.DescriptionTruncated || ev.Tool.SchemaTruncated {
		t.Fatalf("static evidence was truncated: %+v", ev.Tool)
	}
	if ev.Tool.Description != base.Description || string(ev.Tool.Schema) != string(base.Schema) {
		t.Fatalf("evidence without roles = %+v", ev.Tool)
	}
	if strings.Contains(string(ev.Tool.Schema), `"enum"`) {
		t.Fatalf("evidence invented a role enum: %s", ev.Tool.Schema)
	}
}

func TestApprovalReviewAgentSpawnRoleChangesInvalidateAllow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]role)
	}{
		{"enum", func(roles map[string]role) {
			roles["late"] = role{Name: "late", When: "LATE_WHEN_SENTINEL"}
		}},
		{"when", func(roles map[string]role) {
			r := roles["special"]
			r.When = "CHANGED_WHEN_SENTINEL"
			roles["special"] = r
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastApprovalReview(t)
			ctx := t.Context()
			model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("delegation is in scope")}}
			runner := &approvalCountRunner{}
			e, _ := approvalReviewSetup(t, core.AutoApprove, model, runner)
			bindApprovalModel(t, e)
			s := mustCreate(t, e, SessionConfig{Scope: "review-scope", Delegates: []Delegate{{Name: "special", When: approvalAgentSpawnWhen}}})
			runID, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "delegate work", nil, approvalToolRef(t, "agent_spawn"))
			approvalReviewMakeMainTask(t, e, taskID)
			initial, err := read[sessionRow](ctx, e, "sessions", s.ID)
			if err != nil {
				t.Fatal(err)
			}
			var hookErr error
			approvalReviewAfterDecision = func() {
				hookErr = e.update(ctx, func(tx Transaction) error {
					sess, err := get[sessionRow](tx, "sessions", s.ID)
					if err != nil {
						return err
					}
					// Leave Session.Version unchanged: the expanded evidence
					// digest alone must invalidate the old allow.
					tc.change(sess.Roles)
					return put(tx, "sessions", s.ID, sess)
				})
			}
			call := core.ToolCall{Tool: approvalToolRef(t, "agent_spawn"), Args: raw(map[string]any{"role": "special", "task": "child task"})}
			result, err := e.Tools().Call(ctx, taskID, call)
			if hookErr != nil {
				t.Fatal(hookErr)
			}
			if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != ReviewFailedCode {
				t.Fatalf("stale role change result = %+v, %v", result, err)
			}
			if model.count() != 1 || runner.count() != 0 {
				t.Fatalf("stale allow reviewer=%d runner=%d", model.count(), runner.count())
			}
			if current, err := read[sessionRow](ctx, e, "sessions", s.ID); err != nil || current.Version != initial.Version {
				t.Fatalf("session version = %d, want unchanged %d (%v)", current.Version, initial.Version, err)
			}
			children, err := e.Agents().List(ctx, taskID)
			if err != nil || len(children) != 0 {
				t.Fatalf("stale role change created children: %+v, %v", children, err)
			}
			reviews, err := e.ApprovalReviews(ctx, runID, Page{})
			if err != nil || len(reviews.Items) != 1 || reviews.Items[0].FailureReason != "stale" || reviews.Items[0].ConsumedAt != nil {
				t.Fatalf("stale role change reviews = %+v, %v", reviews.Items, err)
			}
		})
	}
}
