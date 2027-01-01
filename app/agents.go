package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/superquail/quailharness/core"
)

type childRow struct {
	Delivered, Planned bool
	Superseded         bool
	PreviousTaskID     string `json:",omitempty"`
	NextTaskID         string `json:",omitempty"`
	NextRunID          string `json:",omitempty"`
	Key                string
	Child
	ParentID, RunID string
	CancelOrigin    string
	FinishedSeq     int64
	Options         SpawnOptions
	Report          *ChildReport
	Result          ChildResult
}

func (p Profile) validReasoningEffort() bool {
	return p.ReasoningEffort == nil || *p.ReasoningEffort == "" || core.ValidReasoningLevel(*p.ReasoningEffort)
}

func (a agentsService) SaveProfile(ctx context.Context, p Profile, opts ...Option) (Profile, error) {
	return mutate(ctx, a.Engine, "agent.profile", p, opts, func(tx Transaction, o Option) (Profile, error) {
		if strings.TrimSpace(p.Name) == "" || p.Name == "default" || p.Name == "researcher" || p.Name == "reviewer" || p.Mode != "" && !core.ValidMode(p.Mode) || !p.validReasoningEffort() {
			return Profile{}, core.ErrInvalid
		}
		if err := checkTemplate(tx, p.Prompt); err != nil {
			return Profile{}, err
		}
		if _, err := choose(sortedRefs(a.defs), p.Toolset, p.Tools); err != nil {
			return Profile{}, err
		}
		p.ID = uid()
		p.Version = uid()
		return p, put(tx, "profiles", p.ID, p)
	})
}

func findRole(x sessionRow, id, name string) (role, error) {
	if id != "" {
		for _, p := range x.Roles {
			if p.ID == id {
				return p, nil
			}
		}
		return role{}, core.ErrDenied
	}
	if name == "" {
		name = "default"
	}
	p, ok := x.Roles[name]
	if !ok {
		return role{}, unavailableRole(x, name)
	}
	return p, nil
}

func unavailableRole(x sessionRow, name string) error {
	switch x.UnavailableRoles[name] {
	case "model_disabled":
		return ErrModelDisabled
	case "model_missing":
		return ErrModelMissing
	case "denied":
		return core.ErrDenied
	}
	return fmt.Errorf("%w: unknown role %q", core.ErrInvalid, name)
}

func childCounts(all []childRow, runID, parentID string) (total, parallel, siblings int) {
	for _, c := range all {
		if c.RunID != runID {
			continue
		}
		total++
		if !terminal(c.State) {
			parallel++
			if c.ParentID == parentID {
				siblings++
			}
		}
	}
	return
}

func (a agentsService) Spawn(ctx context.Context, parent string, in SpawnOptions, opts ...Option) (Child, error) {
	return a.hostSpawn(ctx, parent, "", in, false, opts...)
}

func (a agentsService) spawn(ctx context.Context, parent, name string, in SpawnOptions, planned bool, opts ...Option) (Child, error) {
	return a.spawnWithReview(ctx, parent, name, in, planned, nil, opts...)
}

// selectChildModel is the single model-binding choice shared by spawn preflight
// and the transactional admit check. It never falls back to another model.
func selectChildModel(p role, parentModelID, override string) (string, error) {
	model := p.ModelID
	if model == "" {
		model = parentModelID
	}
	if override != "" && override != model {
		if p.ModelID != "" || p.Name == "default" || strings.HasPrefix(p.ID, "builtin/") {
			return "", core.ErrConflict
		}
		model = override
	}
	return model, nil
}

func childReasoningEffort(model core.LanguageModel, parent string) string {
	if supportsEffort(model, parent) {
		return parent
	}
	// Only fall back within the ordered levels. "none" and provider-specific
	// values require an exact match, otherwise leave the choice to the model.
	levels := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	for i := slices.Index(levels, parent) - 1; i >= 0; i-- {
		if supportsEffort(model, levels[i]) {
			return levels[i]
		}
	}
	return ""
}

// Revalidate and consume a host review or human grant in the transaction
// that creates the child.
func (a agentsService) spawnWithReview(ctx context.Context, parent, name string, in SpawnOptions, planned bool, pending *approvalHostReview, opts ...Option) (Child, error) {
	if strings.TrimSpace(in.Task) == "" || in.MaxSteps < 0 || badBudget(in.Budget) {
		return Child{}, core.ErrInvalid
	}
	for _, file := range in.Files {
		if !ValidFileHint(file) {
			return Child{}, core.ErrInvalid
		}
	}
	var workspace childWorkspace
	if in.Workspace != (core.WorkspaceRef{}) {
		if in.Isolation != "isolated" {
			return Child{}, core.ErrInvalid
		}
		path, err := a.resolveWorkspace(ctx, in.Workspace)
		if err != nil {
			return Child{}, err
		}
		if a.cfg.InheritBaseline != nil {
			// B0 replay is only safe on a newly provisioned checkout.
			return Child{}, core.ErrUnsupported
		}
		workspace.ref, workspace.path = in.Workspace, path
	} else if in.Isolation == "isolated" && a.worktrees == nil {
		return Child{}, core.ErrUnsupported
	}
	// Serialize admission and checkout only. Child model turns and tools run
	// independently. A repeated key observes the receipt before touching Git.
	if a.worktrees != nil && in.Workspace.ID == "" && in.Isolation != "read_only" {
		select {
		case a.provision <- struct{}{}:
			defer func() { <-a.provision }()
		case <-ctx.Done():
			return Child{}, ctx.Err()
		case <-a.ctx.Done():
			return Child{}, context.Canceled
		}
	}
	var start bool
	var staleReason, checkedModel string
	var hostModel ReviewerSelection
	var parentEffort, requestedEffort, childEffort string
	var explicitEffort bool
	errCheckModel := errors.New("child model requires validation")
	admit := func(tx Transaction, o Option) (Child, error) {
		t, err := get[taskRow](tx, "tasks", parent)
		if err != nil {
			return Child{}, err
		}
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return Child{}, err
		}
		if err = a.checkRunOwner(tx, t.RunID); err != nil {
			return Child{}, err
		}
		x, err := get[sessionRow](tx, "sessions", t.SessionID)
		if err != nil {
			return Child{}, err
		}
		var rv ApprovalReview
		if pending != nil {
			rv, err = get[ApprovalReview](tx, "approval_reviews", pending.Review.ID)
			if err != nil {
				return Child{}, err
			}
			if rv.ConsumedAt != nil || rv.FailureReason != "" {
				return Child{}, errApprovalReviewFailed
			}
			staleReason = approvalStateChange(t, r)
			if staleReason == "" && staleInstruction(ctx, t) {
				staleReason = "instruction_changed"
			}
			if staleReason == "" {
				c := callRow{HostSpawn: true, Call: pending.Call, InstructionVersion: pending.Review.InstructionVersion}
				staleReason, err = a.recheckApproval(tx, t, c, pending.Def, rv, hostModel)
				if err != nil {
					return Child{}, err
				}
			}
			if staleReason != "" {
				return Child{}, errApprovalReviewFailed
			}
		}
		if t.SummaryOnly || r.ChildConversation && t.ID == r.TaskID || t.Depth >= a.cfg.MaxDepth || t.Role == "" || t.ID != r.TaskID && (t.InstanceID == "" || !containsTool(t.Tools, "agent_spawn")) {
			return Child{}, core.ErrDenied
		}
		if sender, _ := ctx.Value(childIdentity{}).(string); sender != "" && sender != t.InstanceID {
			return Child{}, core.ErrDenied
		}
		if t.InstanceID != "" {
			parentInstance, err := get[childRow](tx, "instances", t.InstanceID)
			if err != nil {
				return Child{}, err
			}
			if parentInstance.Report != nil {
				return Child{}, core.ErrConflict
			}
		}
		if t.Cancel || staleInstruction(ctx, t) || t.State != "Running" || r.State != "Running" || !containsTool(x.Allowed, "agent_spawn") {
			return Child{}, core.ErrDenied
		}
		p, err := findRole(x, in.ProfileID, name)
		if err != nil {
			return Child{}, err
		}
		if pending != nil {
			if rv.ID != pending.Review.ID || rv.CallID != pending.Review.CallID ||
				rv.Decision != pending.Review.Decision || rv.ArgsDigest != digest(approvalHostSpawnCall(p.Name, in).Args) {
				staleReason = "call_changed"
				return Child{}, errApprovalReviewFailed
			}
			if rv.Decision == "ask" {
				if err := consumeHostSpawnGrant(tx, t, rv); err != nil {
					return Child{}, err
				}
			} else if rv.Decision != "allow" {
				return Child{}, core.ErrDenied
			}
			at := now()
			rv.ConsumedAt = &at
			if err := put(tx, "approval_reviews", rv.ID, rv); err != nil {
				return Child{}, err
			}
		}
		all, err := rows[childRow](tx, "instances")
		if err != nil {
			return Child{}, err
		}
		total, parallel, active := childCounts(all, r.ID, t.ID)
		if total >= a.cfg.MaxChildren {
			return Child{}, errChildCapacity
		}
		if parallel >= a.cfg.MaxParallel {
			return Child{}, errChildConcurrency
		}
		if r.Limits.Calls > 0 && r.Result.Usage.Calls >= r.Limits.Calls {
			return Child{}, core.ErrBudgetExceeded
		}
		for _, ref := range in.ArtifactRefs {
			if t.InstanceID != "" {
				art, er := artifactByRef(tx, ref)
				if er != nil {
					return Child{}, er
				}
				if !art.accessible(t) {
					return Child{}, core.ErrDenied
				}
			}
			if err = validateArtifact(tx, ref, t.Scope, t.SessionID); err != nil {
				return Child{}, err
			}
		}
		model, err := selectChildModel(p, t.ModelID, in.ModelID)
		if err != nil {
			return Child{}, err
		}
		mode, err := scopedMode(tx, t.Scope, limitMode(a.cfg.Mode, x.AccessMode, t.Mode))
		if err != nil {
			return Child{}, err
		}
		review := t.requiresReview(mode)
		if p.Mode != "" {
			mode = limitMode(mode, p.Mode)
		}
		review = review || mode == core.AutoApprove
		if in.Isolation == "read_only" {
			mode = core.ReadOnly
		}
		refs := p.Tools
		if p.Inherit {
			refs = t.Tools
		}
		var filtered []core.ToolRef
		for _, ref := range refs {
			// Dynamic MCP bindings belong to one task. A child may discover
			// its own approved server later without inheriting the parent's.
			if isTodo(ref.Name) || p.Inherit && isMCP(ref) {
				continue
			}
			if strings.HasPrefix(ref.Name, "agent_") && !isChildTool(ref.Name) && t.Depth+1 >= a.cfg.MaxDepth {
				continue
			}
			if mode == core.ReadOnly && WriteTool(ref.Name) {
				continue
			}
			if t.InstanceID != "" && !hasRef(t.Tools, ref) {
				return Child{}, core.ErrDenied
			}
			if !hasRef(x.Allowed, ref) {
				return Child{}, core.ErrDenied
			}
			filtered = append(filtered, ref)
		}
		if in.Isolation != "" && in.Isolation != "read_only" && in.Isolation != "shared" && in.Isolation != "isolated" {
			return Child{}, core.ErrUnsupported
		}
		writer := mode != core.ReadOnly && hasWrites(filtered)
		allocate := a.worktrees != nil && in.Workspace.ID == "" && (in.Isolation == "isolated" || writer && in.Isolation == "")
		if allocate && mode == core.ReadOnly {
			return Child{}, core.ErrDenied
		}
		if writer && !allocate && in.Isolation != "isolated" && (active > 0 || a.worktrees != nil) {
			return Child{}, errParallelWorkspace
		}
		if err = checkLease(tx, t); err != nil {
			return Child{}, err
		}
		// Resolve credentials only after the same authorization checks as a
		// real spawn. Roll back the provisional grant, then recheck the pin,
		// parent and role efforts and approval on admission, including after checkout.
		effort := t.ReasoningEffort
		if p.ReasoningEffort != nil {
			effort = *p.ReasoningEffort
		}
		if checkedModel == "" {
			checkedModel, parentEffort = model, t.ReasoningEffort
			requestedEffort, explicitEffort = effort, p.ReasoningEffort != nil
			return Child{}, errCheckModel
		}
		if checkedModel != model || parentEffort != t.ReasoningEffort ||
			requestedEffort != effort || explicitEffort != (p.ReasoningEffort != nil) {
			return Child{}, core.ErrConflict
		}
		if workspace.base != "" {
			if !allocate || t.Workspace != workspace.parent.Workspace || t.WorkspacePath != workspace.parent.WorkspacePath ||
				t.Attempt != workspace.parent.Attempt || t.DelegationBase != workspace.parent.DelegationBase || t.DelegationBaseline != workspace.parent.DelegationBaseline || p.Name != workspace.role {
				return Child{}, core.ErrConflict
			}
			if workspace.reserved != workspace.ref.ID {
				return Child{}, core.ErrConflict
			}
			if err = tx.Delete(workspaceGuards, workspace.reserved); err != nil {
				return Child{}, err
			}
			t.DelegationBase = workspace.base
		}
		child := Child{ID: uid(), TaskID: uid(), State: "Running", ModelID: model, ProfileVersion: p.Version, Workspace: workspace.ref, BaseCommit: workspace.base}
		bound := in
		bound.ProfileID = p.ID
		if allocate {
			bound.Workspace, bound.Isolation = workspace.ref, "isolated"
		}
		maxSteps := a.cfg.MaxSteps
		if in.MaxSteps > 0 && (maxSteps == 0 || in.MaxSteps < maxSteps) {
			maxSteps = in.MaxSteps
		}
		if t.Workspace.ID != "" && bound.Isolation != "isolated" {
			return Child{}, core.ErrDenied
		}
		ct := taskRow{Workspace: bound.Workspace, WorkspacePath: workspace.path, Depth: t.Depth + 1, Started: now(), Task: Task{ID: child.TaskID, RunID: r.ID, ParentID: t.ID, State: "Running", Version: 1, Goal: in.Task, Criteria: in.Criteria},
			SessionID: t.SessionID, Scope: t.Scope, InstanceID: child.ID, ModelID: model, Role: p.Name, Prompt: p.Prompt, Template: p.Template, Tools: filtered, Mode: mode, Refs: in.ArtifactRefs, MaxSteps: maxSteps, Budget: in.Budget, Attempt: 1}
		ct.ReasoningEffort = childEffort
		ct.InheritedReview = review
		ct.InitialSnapshot = workspace.initial
		ct.inheritPool(t)
		row := childRow{Key: o.key, Planned: planned, Child: child, ParentID: t.ID, RunID: t.RunID, Options: bound}
		t.Children = append(t.Children, child.ID)
		if err = put(tx, "tasks", ct.ID, ct); err != nil {
			return Child{}, err
		}
		if err = put(tx, "tasks", t.ID, t); err != nil {
			return Child{}, err
		}
		if err = put(tx, "instances", child.ID, row); err != nil {
			return Child{}, err
		}
		if err = checkPools(tx, r, &ct, true); err != nil {
			return Child{}, err
		}
		if allocate && workspace.ref.ID == "" {
			workspace.parent, workspace.role = t, p.Name
			return Child{}, errProvision
		}
		if err = emit(tx, &r, Event{Kind: "agent.started", TaskID: ct.ID, InstanceID: child.ID, Data: raw(child)}); err != nil {
			return Child{}, err
		}
		start = true
		return child, nil
	}
	request := []any{parent, name, in, planned}
	if pending != nil {
		hostModel = a.approvalHostModel()
	}
	c, err := mutate(ctx, a.Engine, "agent.spawn", request, opts, admit)
	if errors.Is(err, errCheckModel) {
		var target core.LanguageModel
		if target, err = a.resolveModel(ctx, checkedModel); err != nil {
			if errors.Is(err, core.ErrNotFound) {
				return Child{}, fmt.Errorf("%w: %w", ErrModelMissing, err)
			}
			return Child{}, err
		}
		childEffort = childReasoningEffort(target, requestedEffort)
		if pending != nil {
			hostModel = a.approvalHostModel()
		}
		c, err = mutate(ctx, a.Engine, "agent.spawn", request, opts, admit)
	}
	if errors.Is(err, errProvision) {
		if err = workspace.create(ctx, a.Engine); err == nil {
			if pending != nil {
				hostModel = a.approvalHostModel()
			}
			c, err = mutate(ctx, a.Engine, "agent.spawn", request, opts, admit)
			if err != nil {
				err = fmt.Errorf("%w (retained workspace %s)", err, workspace.ref.ID)
			}
		}
		if workspace.reserved != "" && (err != nil || !start) {
			err = errors.Join(err, a.finishTree(ctx, workspace.reserved, workspace.ref, ""))
		}
	}
	if err != nil {
		if staleReason != "" && pending != nil {
			// The failed attempt rolled back; mark the review stale in a
			// separate committed write so the audit explains why it was not used.
			_ = a.update(context.WithoutCancel(ctx), func(tx Transaction) error {
				rv, getErr := get[ApprovalReview](tx, "approval_reviews", pending.Review.ID)
				if getErr != nil {
					return getErr
				}
				if rv.ConsumedAt == nil && rv.FailureReason == "" {
					rv.markStale(staleReason)
					return put(tx, "approval_reviews", rv.ID, rv)
				}
				return nil
			})
		}
		return c, err
	}
	if start {
		a.launch(c.TaskID)
	}
	return c, nil
}

func hasWrites(refs []core.ToolRef) bool {
	for _, ref := range refs {
		if WriteTool(ref.Name) {
			return true
		}
	}
	return false
}

func (a agentsService) List(ctx context.Context, parent string) (out []Child, err error) {
	err = a.store.View(ctx, func(tx Reader) error {
		t, err := get[taskRow](tx, "tasks", parent)
		if err != nil {
			return err
		}
		run, err := runHeader(tx, t.RunID)
		if err != nil {
			return err
		}
		for _, id := range t.Children {
			c, err := get[childRow](tx, "instances", id)
			if err != nil {
				return err
			}
			c.State = visibleChildState(c.State, run.State, c.CancelOrigin != "" || c.Superseded)
			out = append(out, c.Child)
		}
		return nil
	})
	return
}

func (a agentsService) Result(ctx context.Context, id string) (ChildResult, error) {
	var result ChildResult
	err := a.store.View(ctx, func(tx Reader) error {
		c, err := get[childRow](tx, "instances", id)
		if err != nil {
			return err
		}
		if terminal(c.State) {
			result = c.Result
			return nil
		}
		run, err := runHeader(tx, c.RunID)
		if err != nil {
			return err
		}
		result = ChildResult{InstanceID: id, TaskID: c.TaskID, State: visibleChildState(c.State, run.State, c.CancelOrigin != "" || c.Superseded)}
		if result.State == "Unknown" {
			return core.ErrOutcomeUnknown
		}
		return core.ErrBusy
	})
	return result, err
}

func visibleChildState(state, runState string, stopping bool) string {
	if terminal(state) {
		return state
	}
	switch {
	case terminal(runState):
		return "Unknown"
	case stopping || runState == "CancelRequested":
		return "CancelRequested"
	}
	return state
}

func (a agentsService) WaitAll(ctx context.Context, ids []string) ([]ChildResult, error) {
	if len(ids) == 0 {
		return nil, core.ErrInvalid
	}
	results := make([]ChildResult, len(ids))
	for i, id := range ids {
		res, err := waitUntil(ctx, a.Engine, func() (ChildResult, bool, error) {
			c, err := a.Result(ctx, id)
			if errors.Is(err, core.ErrBusy) {
				return ChildResult{}, false, nil
			}
			return c, err == nil, err
		})
		if err != nil {
			return nil, err
		}
		results[i] = res
	}
	return results, nil
}

func (c childRow) validateResult() error {
	if !terminal(c.State) || c.Result.InstanceID != c.ID || c.Result.TaskID != c.TaskID || c.Result.State != c.State {
		return core.ErrConflict
	}
	return nil
}

func (a agentsService) WaitNext(ctx context.Context, w ChildWatch) (Event, error) {
	if len(w.IDs) == 0 || w.After < 0 {
		return Event{}, core.ErrInvalid
	}
	var run string
	selected := map[string]bool{}
	for _, id := range w.IDs {
		c, err := read[childRow](ctx, a.Engine, "instances", id)
		if err != nil {
			return Event{}, err
		}
		if run != "" && run != c.RunID {
			return Event{}, core.ErrInvalid
		}
		if c.ID != id || c.RunID == "" {
			return Event{}, core.ErrConflict
		}
		if len(w.IDs) == 1 && terminal(c.State) {
			if err := c.validateResult(); err != nil {
				return Event{}, err
			}
			return Event{Kind: "agent.finished", RunID: c.RunID, TaskID: c.TaskID, InstanceID: c.ID, Seq: c.FinishedSeq, Persistent: true, Data: raw(c.Result)}, nil
		}
		run = c.RunID
		selected[id] = true
	}
	sub, err := a.Events().Subscribe(ctx, run, w.After)
	if err != nil {
		return Event{}, err
	}
	defer sub.Close()
	for {
		ev, err := sub.Next(ctx)
		if err != nil {
			return Event{}, err
		}
		if selected[ev.InstanceID] && (ev.Kind == "agent.finished" || ev.Kind == "agent.message" || ev.Kind == "agent.progress" || ev.Kind == "task.progress") {
			return ev, nil
		}
	}
}

func (a agentsService) Send(ctx context.Context, id, text string, opts ...Option) (Receipt, error) {
	return a.send(ctx, "", id, text, text, opts...)
}

func childSendRejection(c childRow, t taskRow, r runRow) *ChildSendError {
	reason := "child_not_running"
	if terminal(c.State) || c.Report != nil {
		reason = "child_terminal"
		if publicChildReasonCode(c.Result.Reason) != "" {
			reason = c.Result.Reason
		}
	} else if r.State == "CancelRequested" || terminal(r.State) || t.Cancel && c.CancelOrigin == "parent" {
		reason = "parent_stopped"
	}
	return &ChildSendError{State: c.State, Reason: reason}
}

func (a agentsService) send(ctx context.Context, parentID, id, text, body string, opts ...Option) (Receipt, error) {
	return mutate(ctx, a.Engine, "agent.send", []string{parentID, id, text, body}, opts, func(tx Transaction, o Option) (Receipt, error) {
		c, err := get[childRow](tx, "instances", id)
		if err != nil {
			return Receipt{}, err
		}
		if c.ID != id || parentID != "" && c.ParentID != parentID {
			return Receipt{}, core.ErrDenied
		}
		if strings.TrimSpace(text) == "" {
			return Receipt{}, core.ErrInvalid
		}
		t, err := get[taskRow](tx, "tasks", c.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		r, err := get[runRow](tx, "runs", c.RunID)
		if err != nil {
			return Receipt{}, err
		}
		if t.ID != c.TaskID || t.InstanceID != c.ID || t.ParentID != c.ParentID || t.RunID != r.ID || r.ID != c.RunID || t.SessionID != r.SessionID {
			return Receipt{}, core.ErrDenied
		}
		if a.blockedSessions[t.SessionID] {
			return Receipt{}, ErrHistoryOnly
		}
		// A model can never undo a stop. A user following up on a cancelled
		// child starts a separate, versioned attempt via ContinueAgent.
		if terminal(c.State) || c.Report != nil {
			return Receipt{}, childSendRejection(c, t, r)
		}
		if o.version != 0 && o.version != t.Version {
			return Receipt{}, core.ErrConflict
		}
		_, fromModel := ctx.Value(childIdentity{}).(string)
		user := parentID == "" && o.version != 0 && !fromModel
		if t.Cancel || r.State != "Running" {
			return Receipt{}, childSendRejection(c, t, r)
		}
		if user {
			x, err := a.executableSession(tx, t.SessionID)
			if err != nil {
				return Receipt{}, err
			}
			if x.Busy != r.ID || x.Scope != t.Scope {
				return Receipt{}, core.ErrConflict
			}
		}
		if c.State != "Running" || t.State != "Running" {
			return Receipt{}, childSendRejection(c, t, r)
		}
		msg := core.Message{ID: uid(), Role: "user", Text: text, RunID: r.ID}
		inbox := msg
		if user {
			// Keep the verified instruction on the child's private frame.
			// A parent or an unversioned host notice cannot grant authority.
			inbox.ID, inbox.RunID = "", ""
		}
		t.Inbox = append(t.Inbox, inbox)
		if err = put(tx, "tasks", t.ID, t); err != nil {
			return Receipt{}, err
		}
		msg.Text = body
		data := agentMessage{Message: msg, Sender: "user"}
		if parentID != "" {
			data.Sender = "parent"
		}
		return receipt(msg.ID, "Accepted", 1), emit(tx, &r, Event{Kind: "agent.message", TaskID: t.ID, InstanceID: id, Data: raw(data)})
	})
}

func (a agentsService) Interrupt(ctx context.Context, id, reason string, opts ...Option) (Receipt, error) {
	return a.interrupt(ctx, "", id, reason, opts...)
}

func (a agentsService) interrupt(ctx context.Context, parentID, id, reason string, opts ...Option) (Receipt, error) {
	var stop []string
	rec, err := mutate(ctx, a.Engine, "agent.interrupt", []string{parentID, id, reason}, opts, func(tx Transaction, o Option) (Receipt, error) {
		c, err := get[childRow](tx, "instances", id)
		if err != nil {
			return Receipt{}, err
		}
		if c.ID != id || parentID != "" && c.ParentID != parentID {
			return Receipt{}, core.ErrDenied
		}
		t, err := get[taskRow](tx, "tasks", c.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		if o.version != 0 && o.version != t.Version {
			return Receipt{}, core.ErrConflict
		}
		if terminal(c.State) {
			return receipt(c.ID, c.State, t.Version), nil
		}
		r, err := get[runRow](tx, "runs", c.RunID)
		if err != nil {
			return Receipt{}, err
		}
		if r.State != "Running" || t.Cancel {
			return Receipt{}, core.ErrConflict
		}
		origin := "user"
		if parentID != "" || ctx.Value(childIdentity{}) != nil {
			origin = "parent"
		}
		t.Note = reason
		if err := stopAgentTree(tx, &r, &t, c, origin, &stop); err != nil {
			return Receipt{}, err
		}
		return receipt(id, "CancelRequested", t.Version), nil
	})
	if err != nil || terminal(rec.State) {
		return rec, err
	}
	for _, task := range stop {
		a.stopTask(task)
	}
	res, err := a.WaitAll(ctx, []string{id})
	if err == nil {
		rec.State = res[0].State
	}
	return rec, err
}

// Close admission for the entire branch in one transaction. A slow parent
// cannot leave its children executing while it winds down. A replay only
// waits for the original receipts and never signals a newer worker.
func stopAgentTree(tx Transaction, r *runRow, t *taskRow, c childRow, origin string, stop *[]string) error {
	if t.ID != c.TaskID || t.InstanceID != c.ID || t.ParentID != c.ParentID ||
		t.RunID != r.ID || c.RunID != r.ID || t.SessionID != r.SessionID || terminal(t.State) {
		return core.ErrConflict
	}
	if t.Cancel {
		return nil
	}
	t.Cancel, c.CancelOrigin = true, origin
	t.Version++
	if err := put(tx, "tasks", t.ID, t); err != nil {
		return err
	}
	if err := put(tx, "instances", c.ID, c); err != nil {
		return err
	}
	*stop = append(*stop, t.ID)
	for _, id := range t.Children {
		child, err := get[childRow](tx, "instances", id)
		if err != nil {
			return err
		}
		if child.ID != id || child.ParentID != t.ID || child.RunID != r.ID {
			return core.ErrConflict
		}
		if terminal(child.State) {
			continue
		}
		next, err := get[taskRow](tx, "tasks", child.TaskID)
		if err != nil {
			return err
		}
		if err = stopAgentTree(tx, r, &next, child, "parent", stop); err != nil {
			return err
		}
	}
	return emit(tx, r, Event{Kind: "agent.interrupt", TaskID: t.ID, InstanceID: c.ID})
}

type childIdentity struct{}

func (a agentsService) SubmitResult(ctx context.Context, report ChildReport, opts ...Option) (Receipt, error) {
	id, _ := ctx.Value(childIdentity{}).(string)
	if id == "" {
		return Receipt{}, core.ErrDenied
	}
	return mutate(ctx, a.Engine, "agent.report", []any{id, report}, opts, func(tx Transaction, o Option) (Receipt, error) {
		c, err := get[childRow](tx, "instances", id)
		if err != nil {
			return Receipt{}, err
		}
		task, err := get[taskRow](tx, "tasks", c.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		for _, childID := range task.Children {
			child, err := get[childRow](tx, "instances", childID)
			if err != nil {
				return Receipt{}, err
			}
			if !child.Delivered {
				return Receipt{}, core.ErrBusy
			}
		}
		if terminal(c.State) || task.Cancel || c.Report != nil {
			return Receipt{}, core.ErrConflict
		}
		if strings.TrimSpace(report.Conclusion) == "" && len(report.Blockers) == 0 {
			return Receipt{}, core.ErrInvalid
		}
		c.Report = &report
		return receipt(id, "Reported", 1), put(tx, "instances", id, c)
	})
}

type transferRow struct {
	Transfer
	Version  int64
	Accepted bool
}

func (a agentsService) Handoff(ctx context.Context, in Transfer, opts ...Option) (Receipt, error) {
	return mutate(ctx, a.Engine, "agent.handoff", in, opts, func(tx Transaction, o Option) (Receipt, error) {
		t, err := get[taskRow](tx, "tasks", in.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		if err = requireVersion(o, t.Version); err != nil {
			return Receipt{}, err
		}
		c, err := get[childRow](tx, "instances", in.TargetID)
		if err != nil {
			return Receipt{}, err
		}
		if t.State != "Running" || t.Cancel || c.State != "Running" || c.Report != nil || t.RunID != c.RunID || t.InstanceID == in.TargetID {
			return Receipt{}, core.ErrDenied
		}
		if actor, _ := ctx.Value(childIdentity{}).(string); actor != "" && actor != t.InstanceID {
			return Receipt{}, core.ErrDenied
		}
		packet, err := artifactByRef(tx, in.PacketRef)
		if err != nil {
			return Receipt{}, err
		}
		if !packet.accessible(t) {
			return Receipt{}, core.ErrDenied
		}
		in.PacketRef = packet.Ref
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return Receipt{}, err
		}
		if r.State != "Running" {
			return Receipt{}, core.ErrConflict
		}
		id := uid()
		if err = put(tx, "transfers", id, transferRow{in, t.Version, false}); err != nil {
			return Receipt{}, err
		}
		return receipt(id, "Pending", t.Version), emit(tx, &r, Event{Kind: "agent.handoff_proposed", TaskID: t.ID, InstanceID: c.ID, Data: raw(id)})
	})
}

func (a agentsService) Accept(ctx context.Context, id string, opts ...Option) (Receipt, error) {
	return mutate(ctx, a.Engine, "agent.accept", id, opts, func(tx Transaction, o Option) (Receipt, error) {
		x, err := get[transferRow](tx, "transfers", id)
		if err != nil {
			return Receipt{}, err
		}
		t, err := get[taskRow](tx, "tasks", x.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		if err = requireVersion(o, t.Version); err != nil {
			return Receipt{}, err
		}
		if x.Accepted || x.Version != t.Version || t.State != "Running" || t.Cancel {
			return Receipt{}, core.ErrConflict
		}
		c, err := get[childRow](tx, "instances", x.TargetID)
		if err != nil {
			return Receipt{}, err
		}
		if c.State != "Running" || c.Report != nil {
			return Receipt{}, core.ErrConflict
		}
		if target, _ := ctx.Value(childIdentity{}).(string); target != "" && target != c.ID {
			return Receipt{}, core.ErrDenied
		}
		r, err := get[runRow](tx, "runs", t.RunID)
		if err != nil {
			return Receipt{}, err
		}
		dest, err := get[taskRow](tx, "tasks", c.TaskID)
		if err != nil {
			return Receipt{}, err
		}
		if r.State != "Running" || dest.State != "Running" || dest.Cancel {
			return Receipt{}, core.ErrConflict
		}
		if dest.ID == t.ID || dest.InstanceID != c.ID || dest.RunID != r.ID || c.RunID != r.ID || dest.SessionID != t.SessionID || dest.Scope != t.Scope {
			return Receipt{}, core.ErrDenied
		}
		// Acceptance grants just the explicitly selected artifact revision.
		// Never copy the sender's other refs, tool set, model or access mode.
		packet, err := artifactByRef(tx, x.PacketRef)
		if err != nil {
			return Receipt{}, err
		}
		if !packet.accessible(t) {
			return Receipt{}, core.ErrDenied
		}
		if !slices.Contains(dest.Refs, packet.Ref) {
			dest.Refs = append(dest.Refs, packet.Ref)
		}
		if !packet.accessible(dest) {
			return Receipt{}, core.ErrDenied
		}
		msg := core.Message{ID: uid(), RunID: r.ID, Role: "user", Text: string(raw(map[string]string{"handoff_id": id, "source_task_id": t.ID, "packet_ref": packet.Ref}))}
		dest.Inbox = append(dest.Inbox, msg)
		dest.Version++
		x.Accepted = true
		t.Version++
		t.Controller = x.TargetID
		if err = put(tx, "tasks", t.ID, t); err != nil {
			return Receipt{}, err
		}
		if err = put(tx, "tasks", dest.ID, dest); err != nil {
			return Receipt{}, err
		}
		if err = put(tx, "transfers", id, x); err != nil {
			return Receipt{}, err
		}
		if err = emit(tx, &r, Event{Kind: "agent.handoff_accepted", TaskID: t.ID, InstanceID: c.ID, Data: raw(id)}); err != nil {
			return Receipt{}, err
		}
		return receipt(id, "Accepted", t.Version), emit(tx, &r, Event{Kind: "agent.message", TaskID: dest.ID, InstanceID: c.ID, Data: raw(msg)})
	})
}

func roleNames(roles map[string]role) []string {
	var names []string
	for k := range roles {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}
