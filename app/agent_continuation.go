package app

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// AgentFollowup comes directly from the user. A model tool must never be
// able to reinterpret a stop as permission to launch another worker.
type AgentFollowup struct {
	RunID, TaskID, Text string
	SessionVersion      int64
}

// AgentTarget is the new conversation to display after a confirmed send.
type AgentTarget struct{ RunID, TaskID string }

func (c childRow) canContinue() bool {
	return c.State == "Cancelled" && c.Result.Reason == "user_stopped" && c.CancelOrigin != "parent" &&
		c.NextTaskID == "" && !c.Superseded && c.Report == nil && c.validateResult() == nil
}

// ContinueAgent creates a fresh execution identity. The old tool keys,
// receipts, approvals, pending proposals and parent delivery stay immutable.
// A completed parent stays closed. A private run hosts only the child.
func (s *Session) ContinueAgent(ctx context.Context, in AgentFollowup, opts ...Option) (AgentTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.HistoryOnly {
		return AgentTarget{}, ErrHistoryOnly
	}
	if _, fromModel := ctx.Value(childIdentity{}).(string); fromModel {
		return AgentTarget{}, core.ErrDenied
	}
	if in.TaskID == "" || in.RunID == "" || in.SessionVersion < 1 || strings.TrimSpace(in.Text) == "" {
		return AgentTarget{}, core.ErrInvalid
	}
	if len(in.Text) > activityCallLimit {
		return AgentTarget{}, core.ErrLimit
	}
	e := s.e
	var checked string
	var source taskRow
	var approval followupApproval
	approval.hostModel = e.approvalHostModel()
	var historyLimit int
	var launchRoot, launchChild string
	preflight := errors.New("check previous agent binding")
	admit := func(tx Transaction, o Option) (AgentTarget, error) {
		x, err := e.executableSession(tx, s.ID)
		if err != nil {
			return AgentTarget{}, err
		}
		if x.ID != s.ID || x.Scope != s.Scope {
			return AgentTarget{}, core.ErrDenied
		}
		if x.Version != in.SessionVersion {
			return AgentTarget{}, core.ErrConflict
		}
		r, err := get[runRow](tx, "runs", in.RunID)
		if err != nil {
			return AgentTarget{}, err
		}
		t, err := get[taskRow](tx, "tasks", in.TaskID)
		if err != nil {
			return AgentTarget{}, err
		}
		if r.SessionID != x.ID || r.ID != in.RunID || t.ID != in.TaskID || t.InstanceID == "" ||
			t.RunID != r.ID || t.SessionID != x.ID || t.Scope != x.Scope || t.ID == r.TaskID {
			return AgentTarget{}, core.ErrDenied
		}
		if err = requireVersion(o, t.Version); err != nil {
			return AgentTarget{}, err
		}
		old, err := get[childRow](tx, "instances", t.InstanceID)
		if err != nil {
			return AgentTarget{}, err
		}
		parent, err := get[taskRow](tx, "tasks", t.ParentID)
		if err != nil {
			return AgentTarget{}, err
		}
		if old.ID != t.InstanceID || old.ParentID != t.ParentID || old.RunID != r.ID || old.TaskID != t.ID ||
			parent.ID != t.ParentID || parent.SessionID != x.ID || parent.RunID != r.ID || parent.Scope != x.Scope ||
			!slices.Contains(parent.Children, old.ID) || old.ModelID != t.ModelID || old.Workspace != t.Workspace {
			return AgentTarget{}, core.ErrDenied
		}
		if t.State != "Cancelled" || !old.canContinue() {
			return AgentTarget{}, childSendRejection(old, t, r)
		}
		private := terminal(r.State)
		if private {
			if x.Busy != "" || r.State == "Unknown" {
				return AgentTarget{}, core.ErrConflict
			}
		} else {
			if x.Busy != r.ID || r.State != "Running" || parent.State != "Running" || parent.Cancel {
				return AgentTarget{}, core.ErrConflict
			}
			if err := e.checkRunOwner(tx, r.ID); err != nil {
				return AgentTarget{}, err
			}
			if err := checkLease(tx, parent); err != nil {
				return AgentTarget{}, err
			}
			if parent.InstanceID != "" {
				pc, err := get[childRow](tx, "instances", parent.InstanceID)
				if err != nil {
					return AgentTarget{}, err
				}
				if pc.TaskID != parent.ID || pc.State != "Running" || pc.Report != nil {
					return AgentTarget{}, core.ErrConflict
				}
			}
		}
		if err := e.checkFollowup(tx, x, &t, parent, old); err != nil {
			return AgentTarget{}, err
		}
		policyID, revision, err := scopePolicy(tx, t.Scope)
		if err != nil {
			return AgentTarget{}, err
		}
		binding := digest(raw([]any{t, old, x.Version, parent.ID, parent.Attempt, parent.Mode, parent.InstructionVersion, private, policyID, revision}))
		if checked == "" {
			checked, source = binding, t
			if err = approval.prepare(tx, e, t, old.Options, in.Text); err != nil {
				return AgentTarget{}, err
			}
			return AgentTarget{}, preflight
		}
		if checked != binding {
			return AgentTarget{}, core.ErrConflict
		}
		if err = approval.consume(tx, e, t, in.Text); err != nil {
			return AgentTarget{}, err
		}
		if private {
			r, parent, err = e.openAgentConversation(tx, x, o.key)
			if err != nil {
				return AgentTarget{}, err
			}
			launchRoot = parent.ID
		}
		result, err := e.admitFollowup(tx, &r, parent, old, t, in.Text, historyLimit)
		if err == nil {
			launchChild = result.TaskID
		}
		return result, err
	}
	do := func() (AgentTarget, error) {
		return mutate(ctx, e, "agent.continue", []any{s.ID, in}, opts, admit)
	}
	out, err := do()
	if errors.Is(err, preflight) {
		model, resolveErr := e.resolveModel(ctx, source.ModelID)
		if resolveErr != nil {
			return AgentTarget{}, resolveErr
		}
		historyLimit = min(16<<10, core.ContextLimit(model, e.cfg.ContextWindow)/4)
		if runner, ok := e.cfg.Runner.(fixedRunner); ok {
			if source.Workspace != (core.WorkspaceRef{}) || source.WorkspacePath != "" {
				return AgentTarget{}, core.ErrDenied
			}
			if err := validateFixedRoot(ctx, runner, e.cfg.Root); err != nil {
				return AgentTarget{}, err
			}
		} else if source.Workspace.ID != "" {
			path, err := e.resolveWorkspace(ctx, source.Workspace)
			if err != nil {
				return AgentTarget{}, err
			}
			if source.WorkspacePath != path {
				return AgentTarget{}, core.ErrConflict
			}
		}
		if err = approval.authorize(ctx, e, source); err != nil {
			return AgentTarget{}, err
		}
		out, err = do()
		if approval.record.ID != "" && (err != nil || launchChild == "") {
			// A concurrent send may have won this key. Its receipt does not
			// consume our independent review.
			e.recordInactiveApproval(ctx, approval.record, "followup_changed")
		}
	}
	if err != nil {
		return AgentTarget{}, err
	}
	if launchRoot != "" {
		s.Version = in.SessionVersion + 1
		e.launch(launchRoot)
	}
	if launchChild != "" {
		e.launch(launchChild)
	}
	return out, nil
}

// Never grant a changed role, model, workspace or a tool missing from the
// original task. Like recovery, lower the access ceiling before dispatch.
func (e *Engine) checkFollowup(tx Transaction, x sessionRow, t *taskRow, parent taskRow, c childRow) error {
	role, err := findRole(x, c.Options.ProfileID, t.Role)
	if err != nil {
		return err
	}
	if role.Name != t.Role || role.Version != c.ProfileVersion || role.Prompt != t.Prompt || role.Template != t.Template ||
		!containsTool(x.Allowed, "agent_spawn") || t.Depth > e.cfg.MaxDepth || t.Depth != parent.Depth+1 ||
		!core.ValidMode(t.Mode) || c.Options.Workspace != t.Workspace {
		return core.ErrDenied
	}
	model := x.ModelID
	if parent.InstanceID != "" {
		model = parent.ModelID
	}
	bound, err := selectChildModel(role, model, c.Options.ModelID)
	if err != nil || bound != t.ModelID {
		return core.ErrConflict
	}
	t.Mode, err = e.attemptMode(tx, *t)
	if err != nil {
		return err
	}
	t.InheritedReview = t.InheritedReview || t.Mode == core.AutoApprove || x.AccessMode == core.AutoApprove
	if role.Mode != "" {
		t.Mode = limitMode(t.Mode, role.Mode)
	}
	if c.Options.Isolation == "read_only" {
		t.Mode = core.ReadOnly
	}
	allowed := role.Tools
	if role.Inherit {
		allowed = x.Main
		if parent.InstanceID != "" {
			allowed = parent.Tools
		}
	}
	t.Tools = slices.DeleteFunc(t.Tools, func(ref core.ToolRef) bool {
		return isMCP(ref) || isTodo(ref.Name) || !hasRef(x.Allowed, ref) || !hasRef(allowed, ref) ||
			parent.InstanceID != "" && !hasRef(parent.Tools, ref) || t.Mode == core.ReadOnly && WriteTool(ref.Name) ||
			t.Depth >= e.cfg.MaxDepth && strings.HasPrefix(ref.Name, "agent_") && !isChildTool(ref.Name)
	})
	for _, ref := range t.Refs {
		if err := validateArtifact(tx, ref, t.Scope, t.SessionID); err != nil {
			return err
		}
	}
	return nil
}
