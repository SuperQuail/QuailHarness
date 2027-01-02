package approval

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/superquail/quailharness/core"
)

func digest(b []byte) string    { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// ApprovalBinding describes what a reviewer was asked to authorize. The
// caller also checks the single-use CallID and the live dispatch conditions.
// Task/session versions and the exact model input belong to the audit only.
type ApprovalBinding struct {
	RunID, TaskID           string
	Scope                   string
	Mode                    core.AccessMode
	Root                    string
	Workspace               core.WorkspaceRef
	Tool                    core.ToolRef
	ArgsDigest              string
	PolicyID                string
	PolicyRevision          int64
	PolicyVersion           string
	ModelID                 string
	SessionReviewerRevision int64
	GlobalReviewerRevision  int64
	InstructionVersion      int64
	InstructionDigest       string
	TaskDigest              string
	ToolDigest              string
	TargetDigest            string
	JobGeneration           string
}

// The target includes the runner's previously resolved identity and any
// baseline supplied out of band. Live file and command checks still apply.
func (b *ApprovalBinding) BindTarget(call core.ToolCall, binding any) {
	b.TargetDigest = digest(raw([]any{b.Root, b.Workspace, b.Tool, b.ArgsDigest, call.Baseline, binding}))
}

func (b ApprovalBinding) Change(fresh ApprovalBinding) string {
	switch {
	case b.RunID != fresh.RunID || b.TaskID != fresh.TaskID:
		return "call_changed"
	case b.InstructionVersion != fresh.InstructionVersion || b.InstructionDigest != fresh.InstructionDigest:
		return "instruction_changed"
	case b.PolicyID != fresh.PolicyID || b.PolicyRevision != fresh.PolicyRevision || b.PolicyVersion != fresh.PolicyVersion || b.Scope != fresh.Scope || b.Mode != fresh.Mode:
		return "policy_changed"
	case b.ModelID != fresh.ModelID || b.SessionReviewerRevision != fresh.SessionReviewerRevision || b.GlobalReviewerRevision != fresh.GlobalReviewerRevision:
		return "approval_model_changed"
	case b.Root != fresh.Root || b.Workspace != fresh.Workspace:
		return "workspace_changed"
	case b.Tool != fresh.Tool || b.ToolDigest != fresh.ToolDigest:
		return "tool_changed"
	case b.ArgsDigest != fresh.ArgsDigest:
		return "arguments_changed"
	case b.TargetDigest != fresh.TargetDigest || b.JobGeneration != fresh.JobGeneration:
		return "target_changed"
	case b.TaskDigest != fresh.TaskDigest:
		return "task_authorization_changed"
	}
	return ""
}
