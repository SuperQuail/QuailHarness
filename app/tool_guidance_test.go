package app

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestManagedToolApprovalProjection(t *testing.T) {
	for _, name := range []string{"todo_list", "todo_write", "task_create", "task_list", "task_update", "agent_progress", "agent_result", "agent_wait", "agent_list", "agent_models"} {
		host, ok := BuiltinTool(name)
		view := core.ModelTool(host)
		if !ok || !bytes.Contains(host.Schema, []byte("approval_timeout_ms")) || bytes.Contains(view.Schema, []byte("approval_timeout_ms")) || view.Ref != host.Ref {
			t.Errorf("%s: host %s, view %s", name, host.Schema, view.Schema)
		}
	}
	for _, host := range gitDefinitions() {
		if bytes.Contains(core.ModelTool(host).Schema, []byte("approval_timeout_ms")) {
			t.Errorf("unexpected approval control for %s", host.Ref.Name)
		}
	}
	// Standalone handlers may share a name with an App tool.
	host, err := core.DefineTool("task_list", "Inspect external tasks.", object(fields{}), core.ToolRules{})
	if err != nil || !bytes.Contains(core.ModelTool(host).Schema, []byte("approval_timeout_ms")) {
		t.Fatal("custom tool lost its approval control", err)
	}
}

func TestArtifactPublishArgumentGuidance(t *testing.T) {
	d, _ := BuiltinTool("artifact_publish")
	for _, args := range []string{`{"path":"PRIVATE","name":"x"}`, `{"path":"PRIVATE","text":"x"}`, `{"text":"PRIVATE"}`, `{}`} {
		out, err := core.ValidateToolBatch([]core.ToolDef{core.ModelTool(d)}, []core.ProposedCall{{CallID: "call", Tool: d.Ref, Args: json.RawMessage(args)}})
		if err != nil || len(out) != 1 || !out[0].Failed || !strings.Contains(string(out[0].Data), "path alone or both name and text") || bytes.Contains(out[0].Data, []byte("PRIVATE")) {
			t.Error(args, err, out)
		}
	}
}

func TestPatchGuidanceOnReplay(t *testing.T) {
	call := callForTest("call", "apply_patch", `{}`)
	for _, tc := range []struct{ state, code, detail, hint string }{
		{"Denied", "denied", "unsupported_patch_op", "write_file"},
		{"Failed", "invalid", "patch_unified_header", "use bare @@"},
	} {
		if !publicToolReason(tc.detail) {
			t.Fatal("missing public category", tc.detail)
		}
		result := core.ToolResult{State: tc.state, Failure: &core.Failure{Code: tc.code, ReasonCode: tc.detail, Reason: "PRIVATE"},
			Data: raw(map[string]string{"error": tc.detail, "next": "PRIVATE", "reason": "PRIVATE"})}
		data := string(toolFailureFeedback(call, result))
		if !strings.Contains(data, tc.detail) || !strings.Contains(data, tc.hint) || strings.Contains(data, "PRIVATE") {
			t.Fatal(data)
		}
	}
}
