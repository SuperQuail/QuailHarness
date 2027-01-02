package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/superquail/quailharness/core"
)

type grantRow struct {
	ID, PolicyID, ApprovalID, TaskID, Capability, TargetHash, Baseline string
	MaxUses, Used, Version                                             int64
	ExpiresAt                                                          time.Time
	RevokedAt                                                          *time.Time
}

type effectReceipt struct {
	Source, Outcome string
	ReceivedAt      time.Time
}

// An operation may cross the process boundary even if it is a custom tool.
// Treat unclassified handlers as effectful. Queries and internal task plumbing
// do not need an external action ledger.
func effectful(call core.ToolCall) bool {
	name := call.Tool.Name
	_, builtin := BuiltinTool(name)
	return !builtin || WriteTool(name) || name == "job_stop"
}

func effectTarget(c callRow) string {
	if commandTool(c.Call) || c.CommandBinding.File.Path != "" {
		return digest(raw([]any{c.Root, c.Workspace, c.TaskID, c.RunID, c.Result.CallID, c.Result.ActionID, c.PolicyID, c.PolicyRevision, c.Call, c.CommandBinding, c.WorkspaceEscalation, c.ParallelGroup}))
	}
	if c.Workspace.ID != "" {
		return digest(raw([]any{c.Root, c.Workspace, c.Call}))
	}
	return digest(raw([]any{c.Root, c.Call}))
}

func scopePolicy(tx Reader, scope string) (string, int64, error) {
	if scope == "" {
		return defaultPolicyID, 1, nil
	}
	p, err := get[scopeGrant](tx, "policy_scopes", scope)
	if errors.Is(err, core.ErrNotFound) {
		return defaultPolicyID, 1, nil
	}
	if err != nil {
		return "", 0, err
	}
	return p.ID, p.Version, nil
}

func grantKey(id string) string { return "grant/" + id }

func issueGrant(tx Transaction, ap approvalRow, c callRow) error {
	if c.PolicyID != ap.PolicyID || c.GrantID != grantKey(ap.ID) || effectTarget(c) != ap.TargetHash {
		return core.ErrDenied
	}
	return put(tx, "grants", c.GrantID, grantRow{
		ID: c.GrantID, PolicyID: ap.PolicyID, ApprovalID: ap.ID, TaskID: c.TaskID,
		Capability: c.Call.Tool.Name, TargetHash: ap.TargetHash, Baseline: ap.Baseline,
		MaxUses: 1, Version: 1,
	})
}

func consumeGrant(tx Transaction, c callRow) error {
	g, err := get[grantRow](tx, "grants", c.GrantID)
	if err != nil {
		return err
	}
	if !g.ExpiresAt.IsZero() && !now().Before(g.ExpiresAt) || g.RevokedAt != nil || g.Used != 0 || g.MaxUses != 1 ||
		g.PolicyID != c.PolicyID || g.ApprovalID != c.Result.ApprovalID ||
		g.TargetHash != effectTarget(c) || g.TaskID != c.TaskID || g.Capability != c.Call.Tool.Name {
		return core.ErrDenied
	}
	g.Used++
	g.Version++
	return put(tx, "grants", c.GrantID, g)
}

func revokeActionGrant(tx Transaction, id string, o Option) (Receipt, error) {
	g, err := get[grantRow](tx, "grants", id)
	if err != nil {
		return Receipt{}, err
	}
	if o.version != 0 && g.Version != o.version {
		return Receipt{}, core.ErrConflict
	}
	if g.RevokedAt == nil {
		ts := now()
		g.RevokedAt = &ts
		g.Version++
		if err = put(tx, "grants", id, g); err != nil {
			return Receipt{}, err
		}
	}
	return receipt(id, "Revoked", g.Version), nil
}

func revokeScopeGrants(tx Transaction, scope string) error {
	grants, err := rows[grantRow](tx, "grants")
	if err != nil {
		return err
	}
	for _, g := range grants {
		if g.RevokedAt != nil {
			continue
		}
		t, err := get[taskRow](tx, "tasks", g.TaskID)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if t.Scope != scope {
			continue
		}
		ts := now()
		g.RevokedAt = &ts
		g.Version++
		if err = put(tx, "grants", g.ID, g); err != nil {
			return err
		}
	}
	return nil
}

// Mark an effectful call Prepared before committing the initial callRow.
func prepareEffect(c *callRow) {
	if c.Effect && c.Result.State == "Running" {
		c.EffectState = "Prepared"
	}
}

// Read-only calls and calls that consume a grant use the same dispatch checks.
// Only the former can use a read transaction. A review validates its own
// binding below so the audit can distinguish the cause of invalidation.
func (e *Engine) dispatchTask(r Reader, c callRow) (taskRow, string, error) {
	task, err := get[taskRow](r, "tasks", c.TaskID)
	if err != nil {
		return taskRow{}, "", err
	}
	run, err := get[runRow](r, "runs", c.RunID)
	if err != nil {
		return taskRow{}, "", err
	}
	if task.ID != c.TaskID || task.RunID != c.RunID || run.ID != c.RunID {
		return taskRow{}, "", core.ErrDenied
	}
	if reason := approvalStateChange(task, run); reason != "" {
		if c.ReviewID != "" {
			return task, reason, nil
		}
		return taskRow{}, "", core.ErrDenied
	}
	if err = checkLease(r, task); err != nil {
		return taskRow{}, "", err
	}
	if c.ReviewID == "" {
		if task.InstructionVersion != c.InstructionVersion || task.Workspace != c.Workspace ||
			task.root(e.cfg.Root) != c.Root || !hasRef(task.Tools, c.Call.Tool) ||
			e.needsLoad(c.Call.Tool) && !hasRef(task.Loaded, c.Call.Tool) {
			return taskRow{}, "", core.ErrDenied
		}
		policy, rev, err := scopePolicy(r, task.Scope)
		if err != nil {
			return taskRow{}, "", err
		}
		if policy != c.PolicyID || rev != c.PolicyRevision {
			return taskRow{}, "", core.ErrDenied
		}
	}
	return task, "", nil
}

// Check the current policy again in the same transaction that consumes the
// single-use grant. Never call host code from inside this transaction.
func (e *Engine) beginDispatch(ctx context.Context, c callRow) error {
	remote := e.remote != (remoteTarget{}) && c.Effect && (core.WriteTool(c.Call.Tool.Name) || c.Call.Tool.Name == "job_stop")
	if remote {
		if _, err := e.remoteRunner(); err != nil {
			return err
		}
	}
	if !c.Effect && c.GrantID == "" && c.ReviewID == "" {
		return e.store.View(ctx, func(r Reader) error {
			_, _, err := e.dispatchTask(r, c)
			return err
		})
	}
	var def core.ToolDef
	var hostModel ReviewerSelection
	var hostChange string
	if c.ReviewID != "" {
		var task taskRow
		var mode core.AccessMode
		err := e.store.View(ctx, func(r Reader) error {
			var err error
			task, err = get[taskRow](r, "tasks", c.TaskID)
			if err == nil && e.cfg.Policy != nil {
				mode, err = e.attemptMode(r, task)
			}
			return err
		})
		if err != nil {
			return err
		}
		// Resolve the definition outside the transaction: host tool catalogs
		// are not readable inside a store transaction. A failed lookup leaves
		// the zero definition, which no longer matches the tool digest.
		if def, err = e.toolDefinition(ctx, task, c.Call.Tool); err != nil {
			def = core.ToolDef{}
		}
		hostChange = e.reviewedHostPolicy(ctx, task, mode, c)
		hostModel = e.approvalHostModel()
	}
	reviewDecided := false
	err := e.update(ctx, func(tx Transaction) error {
		task, inactive, err := e.dispatchTask(tx, c)
		if err != nil {
			return err
		}
		if c.ReviewID != "" {
			if inactive == "" {
				inactive = hostChange
			}
			failed, err := e.consumeApprovalReview(tx, &c, task, def, hostModel, inactive)
			if err != nil {
				return err
			}
			if failed {
				reviewDecided = true
				return nil
			}
		}
		if commandTool(c.Call) {
			if err = e.checkCommandBinding(tx, task, c); err != nil {
				return err
			}
			if c.Result.ApprovalID != "" || c.GrantID != "" {
				ap, er := get[approvalRow](tx, "approvals", c.Result.ApprovalID)
				if er != nil {
					return er
				}
				if !c.matchesCommandApproval(ap) || ap.State != "Approved" || c.GrantID != grantKey(ap.ID) {
					return core.ErrDenied
				}
			}
		}
		if c.GrantID != "" {
			if err = consumeGrant(tx, c); err != nil {
				return err
			}
			if task.ApprovalExecutors == nil {
				task.ApprovalExecutors = make(map[string]string)
			}
			owner := ""
			if e.owner != nil {
				owner = e.owner.ID
			}
			task.ApprovalExecutors[c.Result.CallID] = owner
			if err = put(tx, "tasks", task.ID, task); err != nil {
				return err
			}
		}
		if !c.Effect {
			return nil
		}
		cur, err := get[callRow](tx, "tool_calls", c.Result.CallID)
		if err != nil {
			return err
		}
		if cur.EffectState != "Prepared" || effectTarget(cur) != effectTarget(c) || cur.Result.ActionID != c.Result.ActionID {
			return core.ErrConflict
		}
		ts := now()
		cur.EffectState = "Dispatched"
		cur.DispatchedAt = &ts
		if remote {
			if err := e.beginRemoteTool(tx, task, cur); err != nil {
				return err
			}
		}
		return put(tx, "tool_calls", cur.Result.CallID, cur)
	})
	if err != nil {
		return err
	}
	if reviewDecided {
		return errApprovalReviewFailed
	}
	return nil
}

// A lost reply is a distinct observation. Later reconciliation retains that
// evidence while updating the call's latest known outcome.
func (e *Engine) settleTool(tx Transaction, c *callRow, source string) error {
	if err := e.recordJobResult(tx, c); err != nil {
		return err
	}
	if err := recordEffectResult(tx, c, source); err != nil {
		return err
	}
	if e.remote != (remoteTarget{}) && c.Effect {
		if err := settleRemoteTool(tx, c, source); err != nil {
			return err
		}
	}
	return put(tx, "tool_calls", c.Result.CallID, *c)
}

func recordLostToolReceipt(tx Transaction, c *callRow) error {
	c.Result.State = "Unknown"
	c.Result.Failure = &core.Failure{Code: "lost_receipt", Reason: errUnknown.Error()}
	if err := recordEffectResult(tx, c, "recovery"); err != nil {
		return err
	}
	return put(tx, "tool_calls", c.Result.CallID, c)
}

func recordEffectResult(tx Transaction, c *callRow, source string) error {
	if c.GrantID != "" && !c.HostSpawn {
		task, err := get[taskRow](tx, "tasks", c.TaskID)
		if err != nil {
			return err
		}
		if err := endApprovalExecution(tx, task, c.Result.CallID); err != nil {
			return err
		}
	}
	// Recovery may find a call after approval but before grant consumption.
	// Close the unused authorization without making a second dispatch.
	if c.GrantID != "" && c.Result.State != "Succeeded" {
		g, err := get[grantRow](tx, "grants", c.GrantID)
		if err != nil {
			return err
		}
		if g.Used == 0 && g.RevokedAt == nil {
			ts := now()
			g.RevokedAt = &ts
			g.Version++
			if err = put(tx, "grants", c.GrantID, g); err != nil {
				return err
			}
		}
	}
	if !c.Effect {
		return nil
	}
	c.EffectState = c.Result.State
	rec := effectReceipt{Source: source, Outcome: c.Result.State, ReceivedAt: now()}
	if i := slices.IndexFunc(c.Receipts, func(r effectReceipt) bool { return r.Source == source }); i >= 0 {
		c.Receipts[i] = rec
	} else {
		c.Receipts = append(c.Receipts, rec)
	}
	return nil
}

func (e *Engine) reconcileEffect(ctx context.Context, c callRow) (Receipt, error) {
	id := c.Result.CallID
	if c.Result.State != "Unknown" {
		return Receipt{ID: id, State: c.Result.State, CallID: id, ActionID: c.Result.ActionID}, nil
	}
	var recon Reconciler
	switch {
	case e.handlers[c.Call.Tool] != nil:
		return Receipt{}, core.ErrUnsupported
	case isMCP(c.Call.Tool):
		recon, _ = e.cfg.Extensions.(Reconciler)
	default:
		recon, _ = e.cfg.Runner.(Reconciler)
	}
	if recon == nil {
		return Receipt{}, core.ErrUnsupported
	}
	if e.remote != (remoteTarget{}) && (core.WriteTool(c.Call.Tool.Name) || c.Call.Tool.Name == "job_stop") {
		if _, err := e.remoteRunner(); err != nil {
			return Receipt{}, err
		}
		a, err := read[remoteAction](ctx, e, remoteActions, c.Result.ActionID)
		if err != nil {
			return Receipt{}, err
		}
		if !a.Agent || !a.Target.sameWorkspace(e.remote) || a.CallID != id || a.Digest != effectTarget(c) {
			return Receipt{}, core.ErrConflict
		}
	}
	result, err := recon.Reconcile(ctx, c.Result.ActionID)
	if err != nil {
		return Receipt{}, err
	}
	if result.ActionID != c.Result.ActionID || result.CallID != id || result.State == "Unknown" || !terminal(result.State) && result.State != "Denied" || len(result.Data) > core.MaxToolBytes {
		return Receipt{}, core.ErrInvalid
	}
	if len(result.Data) > 0 && !json.Valid(result.Data) {
		return Receipt{}, core.ErrInvalid
	}
	// A reconciler can attest to an effect. It cannot issue an App approval
	// decision or provide a trusted failure payload for the model or UI.
	if result.State != "Succeeded" {
		result.Failure = reconciledFailure(result)
		if result.Failure == nil {
			return Receipt{}, core.ErrInvalid
		}
		if (c.Call.Tool.Name == "exec_command" || c.Call.Tool.Name == "job_output") && result.State != "Denied" {
			result.Data = reconciledCommandOutput(result.Data)
		} else {
			result.Data = nil
		}
	} else if result.Failure != nil {
		return Receipt{}, core.ErrInvalid
	}
	result.ApprovalID = c.Result.ApprovalID
	err = e.update(ctx, func(tx Transaction) error {
		current, err := get[callRow](tx, "tool_calls", id)
		if err != nil {
			return err
		}
		if current.Result.State != "Unknown" {
			if current.Result.State != result.State {
				return core.ErrConflict
			}
			return nil
		}
		current.Result = result
		if err = e.settleTool(tx, &current, "reconcile"); err != nil {
			return err
		}
		c = current
		run, err := get[runRow](tx, "runs", c.RunID)
		if err != nil {
			return err
		}
		return emit(tx, &run, Event{Kind: "tool.reconciled", TaskID: c.TaskID, Data: raw(id)})
	})
	if err == nil {
		e.watchJob(c)
	}
	return Receipt{ID: id, State: result.State, CallID: id, ActionID: result.ActionID}, err
}
