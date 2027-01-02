package approval

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

type Approval struct {
	ReasonCode   string `json:",omitempty"`
	ExternalRead bool
	// ReviewID links a human decision to the reviewer's request for confirmation.
	// Arguments is the complete tool input for that decision.
	ReviewID, Arguments                                          string
	Root                                                         string
	WorkspaceEscalation                                          bool
	ID, TaskID, CallID, Applicant, Purpose, TargetHash, Baseline string
	Command, Diff, Recipient, Risk, Alternative, NodeID          string
	Paths                                                        []string
	ExpiresAt                                                    time.Time
	MaxMicroUSD                                                  *int64
	Version                                                      int64
}

type Resolution struct {
	ApprovalID string
	Choice     core.Choice
	Reason     string
}

// ExpiresAt bounds only the human wait. Zero means no time limit. The
// permission policy, target identity and task lease still apply at launch.
func (a Approval) Expired(at time.Time) bool {
	return !a.ExpiresAt.IsZero() && !at.Before(a.ExpiresAt)
}

func Deadline(call core.ToolCall, now time.Time) time.Time {
	var in struct {
		Timeout int64 `json:"approval_timeout_ms"`
	}
	if json.Unmarshal(call.Args, &in) != nil || in.Timeout <= 0 || in.Timeout > 2147483647 {
		return time.Time{}
	}
	return now.Add(time.Duration(in.Timeout) * time.Millisecond)
}

// Describe fills the fields shown in a human confirmation. The host provides
// the actual identity, grant binding and workspace scope.
func (ap *Approval) Describe(call core.ToolCall, command bool, externalPath, preflight string) {
	var in struct {
		Path, From, To, Content, Patch string
		PatchRef                       string `json:"patch_ref"`
		Edits                          json.RawMessage
		Baselines                      map[string]string
	}
	_ = json.Unmarshal(call.Args, &in)

	if externalPath != "" {
		ap.ReasonCode = "external_access"
		in.Path = externalPath
		ap.Arguments = string(call.Args)
	}
	if ap.ReviewID != "" {
		ap.Arguments = string(call.Args)
	}
	if command {
		// Keep argument boundaries, the interpreter and execution options visible.
		ap.Command = string(call.Args)
		if ap.WorkspaceEscalation {
			ap.ReasonCode = "sandbox_escalation"
			extra := ap.Risk
			reason := strings.TrimSpace(preflight)
			if reason == "" {
				reason = "执行器要求在文件沙箱外运行此命令。"
			}
			ap.Risk = "单次命令获得该用户全部文件权限。本次执行将脱离文件沙箱。原因：" + reason
			if extra != "" && extra != preflight {
				ap.Risk += "\n" + extra
			}
		}
	}
	ap.Diff = in.Content + in.Patch
	if in.Edits != nil {
		ap.Diff = string(in.Edits)
	}
	if in.PatchRef != "" {
		ap.Diff = "artifact " + in.PatchRef
	}
	for path := range in.Baselines {
		ap.Paths = append(ap.Paths, path)
	}
	slices.Sort(ap.Paths)
	for _, p := range []string{in.Path, in.From, in.To} {
		if p != "" {
			ap.Paths = append(ap.Paths, p)
		}
	}
}

type Confirmation struct {
	Approval
	RunID, Scope, State                     string
	PolicyID, ResolutionKey, DecisionReason string
	ResolvedAt                              time.Time
}

// Matches binds a human grant to one attempt, task and exact target.
func (ap Confirmation) Matches(rv ApprovalReview, id, scope, target string) bool {
	return ap.State == "Approved" && ap.ID == id && id != "" && ap.ReviewID == rv.ID && ap.CallID == rv.CallID && ap.TaskID == rv.TaskID &&
		ap.RunID == rv.RunID && ap.Scope == scope && ap.PolicyID == rv.PolicyID && ap.TargetHash == target
}

func (rv ApprovalReview) ConfirmationReason() string {
	if rv.Source == "fallback" {
		return "审批服务暂时不可用，未完成自动评审。请检查本次操作后决定是否允许。"
	}
	risk := map[string]string{"low": "低风险", "medium": "中风险", "high": "高风险"}[rv.Risk]
	return risk + " · " + rv.Reason
}
