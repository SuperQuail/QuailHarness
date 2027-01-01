package app

import (
	"context"

	"github.com/superquail/quailharness/core"
)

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
}

// Use the full constraints and tool definition before any prompt clipping.
// Only a delegation can change meaning when a role or inherited tool set
// changes. Ordinary calls check availability of the requested tool alone.
func (b *ApprovalBinding) bindAuthority(t taskRow, s sessionRow, def core.ToolDef, inputs []string) {
	b.InstructionVersion = t.InstructionVersion
	b.InstructionDigest = digest(raw(inputs))
	b.ToolDigest = digest(raw([]any{def.Ref, def.Description, digest(def.Schema)}))
	task := []any{
		t.SessionID, s.ID, s.Scope, s.AccessMode, s.ReferenceMode,
		t.ParentID, t.InstanceID, t.Attempt, t.Controller, t.Role, t.Prompt, t.Template,
		t.Goal, t.Criteria, t.Refs, t.InheritedReview,
	}
	if b.Tool.Name == "agent_spawn" {
		task = append(task, t.ModelID, t.Tools, s.Allowed, s.Roles)
	}
	b.TaskDigest = digest(raw(task))
}

// The target includes the runner's previously resolved identity and any
// baseline supplied out of band. Live file and command checks still apply.
func (b *ApprovalBinding) bindTarget(call core.ToolCall, binding commandBinding) {
	b.TargetDigest = digest(raw([]any{b.Root, b.Workspace, b.Tool, b.ArgsDigest, call.Baseline, binding}))
}

func (b ApprovalBinding) change(fresh ApprovalBinding) string {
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
	case b.TargetDigest != fresh.TargetDigest:
		return "target_changed"
	case b.TaskDigest != fresh.TaskDigest:
		return "task_authorization_changed"
	}
	return ""
}

func approvalStateChange(t taskRow, r runRow) string {
	switch {
	case t.Cancel || r.State == "CancelRequested":
		return "cancelled"
	case t.State != "Running" || r.State != "Running":
		return "inactive"
	}
	return ""
}

// The host can offer a planned delegation even when the model itself has no
// tools. Its session permissions and the selected role are checked on spawn.
func (e *Engine) recheckApproval(tx Reader, t taskRow, c callRow, def core.ToolDef, review ApprovalReview, hostModel ReviewerSelection) (string, error) {
	if t.InstructionVersion != c.InstructionVersion {
		return "instruction_changed", nil
	}
	if !c.HostSpawn && (!hasRef(t.Tools, c.Call.Tool) || e.needsLoad(c.Call.Tool) && !hasRef(t.Loaded, c.Call.Tool)) {
		return "tool_changed", nil
	}
	fresh, err := e.approvalSnapshotFrom(tx, t, c.Call, def, hostModel, true)
	if err != nil {
		return "", err
	}
	fresh.bindTarget(c.Call, c.CommandBinding)
	return review.ApprovalBinding.change(fresh.ApprovalBinding), nil
}

func (rv *ApprovalReview) markStale(reason string) {
	rv.FailureReason, rv.StaleReason = "stale", reason
}

// Preserve a failed audit if a state transition prevented the transaction
// that would have created the call from committing.
func (e *Engine) recordInactiveApproval(ctx context.Context, rv ApprovalReview, reason string) {
	rv.Decision = ""
	rv.markStale(reason)
	_ = e.update(context.WithoutCancel(ctx), func(tx Transaction) error {
		return put(tx, "approval_reviews", rv.ID, rv)
	})
}
