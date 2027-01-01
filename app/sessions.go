package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Session serializes sends from this handle. Separate handles coordinate via Version.
type Session struct {
	SessionInfo
	e  *Engine
	mu sync.Mutex
}

type sessionRow struct {
	ParentID string
	ForkAt   core.ForkPoint
	SessionInfo
	ApprovalModelRevision int64
	Busy                  string
	Template              TemplateRef
	Allowed, Main         []core.ToolRef
	Roles                 map[string]role
	UnavailableRoles      map[string]string `json:",omitempty"`
	Budget                Budget
	Temporary             bool
	InternalHistory       bool
	Seq                   int64
	// ContextAnchor is the last completed main-session token measurement.
	// It is bounded to one model id and never read for summary tasks or
	// detached children.
	ContextAnchor *core.ContextAnchor
}

type role struct {
	ID, Name, When, Prompt, ModelID, Version string
	ReasoningEffort                          *string `json:"reasoningEffort,omitempty"`
	Mode                                     core.AccessMode
	Template                                 TemplateRef
	Tools                                    []core.ToolRef
	Inherit                                  bool
}

func Reviewer() Delegate {
	return Delegate{ProfileID: "builtin/reviewer:1", When: "Review changes for regressions, missing tests and unsupported claims."}
}

func Researcher() Delegate {
	return Delegate{ProfileID: "builtin/researcher:1", When: "Trace an implementation across files and gather evidence."}
}

const (
	defaultWhen      = "Handle a self-contained task that needs no specialist."
	reviewerPrompt   = "Review the actual changes. Prioritize concrete regressions and missing checks. Cite the relevant code, explain the impact, and separate verified findings from open questions."
	researcherPrompt = "Trace the relevant code paths. Return a concise answer with file locations and evidence. Identify gaps that the available sources cannot resolve."
)

func containsTool(tools []core.ToolRef, name string) bool {
	for _, ref := range tools {
		if ref.Name == name {
			return true
		}
	}
	return false
}

func hasRef(tools []core.ToolRef, ref core.ToolRef) bool {
	for _, r := range tools {
		if ref == r {
			return true
		}
	}
	return false
}

func sortedRefs(defs map[core.ToolRef]core.ToolDef) []core.ToolRef {
	refs := make([]core.ToolRef, 0, len(defs))
	for ref := range defs {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	return refs
}

func choose(allowed []core.ToolRef, set toolset.Set, extra []core.ToolRef) ([]core.ToolRef, error) {
	if !set.IsSet() && extra == nil {
		return allowed, nil
	}
	if err := set.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", core.ErrInvalid, err)
	}
	if set.IsSet() && len(set.Names()) == 0 && len(extra) > 0 {
		return nil, core.ErrInvalid
	}
	refs := make([]core.ToolRef, 0)
	for _, name := range set.Names() {
		def, ok := BuiltinTool(name)
		if !ok {
			return nil, core.ErrUnsupported
		}
		refs = append(refs, def.Ref)
	}
	for _, ref := range extra {
		if !hasRef(refs, ref) {
			refs = append(refs, ref)
		}
	}
	for _, ref := range refs {
		if !hasRef(allowed, ref) {
			return nil, fmt.Errorf("%w: tool %s@%s outside session", core.ErrDenied, ref.Name, ref.Version)
		}
	}
	return refs, nil
}

func (e *Engine) roles(tx Reader, allowed []core.ToolRef, delegates []Delegate) (map[string]role, error) {
	out := map[string]role{}
	if !containsTool(allowed, "agent_spawn") {
		if len(delegates) > 0 {
			return nil, fmt.Errorf("%w: enable toolset.Delegation", core.ErrUnsupported)
		}
		return out, nil
	}
	out["default"] = role{ID: "builtin/default:1", Name: "default", When: defaultWhen, Version: "1", Inherit: true}
	for _, d := range delegates {
		if strings.TrimSpace(d.When) == "" {
			return nil, core.ErrInvalid
		}
		p := Profile{Name: d.Name, ModelID: d.ModelID, ReasoningEffort: d.ReasoningEffort, Mode: d.Mode, Toolset: d.Toolset, Tools: d.Tools, ID: uid(), Version: "1"}
		if d.ProfileID != "" {
			if d.Name != "" || d.ModelID != "" || d.ReasoningEffort != nil || d.Mode != "" || d.Prompt != "" || d.Toolset.IsSet() || d.Tools != nil {
				return nil, core.ErrInvalid
			}
			switch d.ProfileID {
			case "builtin/reviewer:1", "builtin/researcher:1":
				p.ID = d.ProfileID
				p.Name = strings.TrimSuffix(strings.TrimPrefix(d.ProfileID, "builtin/"), ":1")
				p.Mode = core.ReadOnly
				p.Toolset = toolset.Reviewer()
				d.Prompt = researcherPrompt
				if p.Name == "reviewer" {
					d.Prompt = reviewerPrompt
				}
			default:
				var err error
				p, err = get[Profile](tx, "profiles", d.ProfileID)
				if err != nil {
					return nil, err
				}
			}
		}
		if p.Name == "" || strings.TrimSpace(p.Name) != p.Name || p.Mode != "" && !core.ValidMode(p.Mode) || !p.validReasoningEffort() {
			return nil, core.ErrInvalid
		}
		if _, ok := out[p.Name]; ok {
			return nil, fmt.Errorf("%w: duplicate role %s", core.ErrInvalid, p.Name)
		}
		if !strings.HasPrefix(p.ID, "builtin/") && (p.Name == "researcher" || p.Name == "reviewer") {
			return nil, core.ErrInvalid
		}
		if p.Mode != "" && modeLevel(p.Mode) > modeLevel(e.cfg.Mode) {
			return nil, core.ErrDenied
		}
		refs, err := choose(allowed, p.Toolset, p.Tools)
		if err != nil {
			return nil, err
		}
		inherit := !p.Toolset.IsSet() && p.Tools == nil
		if inherit {
			refs = nil
		}
		out[p.Name] = role{ID: p.ID, Name: p.Name, When: d.When, Prompt: d.Prompt, ModelID: p.ModelID, ReasoningEffort: p.ReasoningEffort, Mode: p.Mode, Version: p.Version, Tools: refs, Template: p.Prompt, Inherit: inherit}
	}
	return out, nil
}

func modeLevel(m core.AccessMode) int {
	switch m {
	case core.FullAccess:
		return 4
	case core.AutoApprove:
		return 3
	case core.WorkspaceWrite:
		return 2
	case core.ReadOnly:
		return 1
	}
	return 0
}

// limitMode narrows a value with the ceilings that are actually set. An empty
// ceiling inherits instead of clearing the value.
func narrowMode(mode core.AccessMode, ceilings ...core.AccessMode) core.AccessMode {
	for _, ceiling := range ceilings {
		if ceiling != "" {
			mode = limitMode(mode, ceiling)
		}
	}
	return mode
}

// clampTools keeps only names the engine already offers, so host settings can
// never add a tool. An unavailable name is dropped instead of failing the new
// session, and a set left with nothing explicitly disables tools.
func clampTools(set toolset.Set, allowed []core.ToolRef) (toolset.Set, error) {
	if !set.IsSet() {
		return set, nil
	}
	if err := set.Validate(); err != nil {
		return set, fmt.Errorf("%w: %v", core.ErrInvalid, err)
	}
	names := make([]string, 0, len(set.Names()))
	for _, name := range set.Names() {
		if def, ok := BuiltinTool(name); ok && hasRef(allowed, def.Ref) {
			names = append(names, name)
		}
	}
	return toolset.Only(names...), nil
}

// clampDelegates keeps host-configured roles inside the engine ceiling: a role
// can never hold a mode or a tool above what the new session already has.
// A published profile keeps its own validation.
func clampDelegates(delegates []Delegate, engine core.AccessMode, allowed []core.ToolRef) ([]Delegate, error) {
	if len(delegates) == 0 {
		return delegates, nil
	}
	out := make([]Delegate, 0, len(delegates))
	for _, d := range delegates {
		if d.ProfileID != "" {
			out = append(out, d)
			continue
		}
		if d.Mode != "" {
			if !core.ValidMode(d.Mode) {
				return nil, fmt.Errorf("%w: role %s mode", core.ErrInvalid, d.Name)
			}
			d.Mode = limitMode(engine, d.Mode)
		}
		set, err := clampTools(d.Toolset, allowed)
		if err != nil {
			return nil, err
		}
		d.Toolset = set
		if d.Tools != nil {
			tools := make([]core.ToolRef, 0, len(d.Tools))
			for _, ref := range d.Tools {
				if hasRef(allowed, ref) {
					tools = append(tools, ref)
				}
			}
			d.Tools = tools
		}
		out = append(out, d)
	}
	return out, nil
}

// sessionDefaults reads the host settings for a new session at one scope. The
// result is validated and already limited by the engine, so settings can never
// widen permission or tools. A missing callback keeps the previous behavior.
func (e *Engine) sessionDefaults(ctx context.Context, scope string) (SessionConfig, error) {
	if e.cfg.SessionDefaults == nil {
		return SessionConfig{}, nil
	}
	d, err := e.cfg.SessionDefaults(ctx, scope)
	if err != nil {
		return SessionConfig{}, err
	}
	// Settings only pick the values a new session owns. Identity, title,
	// budget and template stay with the caller.
	d.ID, d.Title, d.Budget, d.Temporary, d.Prompt = "", "", Budget{}, false, TemplateRef{}
	if d.Mode != "" && !core.ValidMode(d.Mode) {
		return SessionConfig{}, fmt.Errorf("%w: invalid default access mode", core.ErrInvalid)
	}
	if d.Mode != "" {
		d.Mode = limitMode(e.cfg.Mode, d.Mode)
	}
	if err = e.clampSession(&d); err != nil {
		return SessionConfig{}, err
	}
	return d, nil
}

func (e *Engine) clampSession(d *SessionConfig) error {
	defs := sortedRefs(e.defs)
	var err error
	if d.Toolset, err = clampTools(d.Toolset, defs); err != nil {
		return err
	}
	if d.MainToolset, err = clampTools(d.MainToolset, defs); err != nil {
		return err
	}
	d.Delegates, err = clampDelegates(d.Delegates, e.cfg.Mode, defs)
	return err
}

// mergeSession adopts the host settings a caller left open. An explicit caller
// value wins, the host default still bounds the result and the engine bounds
// both, so a read-only engine never yields a writable new session.
func mergeSession(c, d SessionConfig, engine core.AccessMode) (SessionConfig, error) {
	if c.Mode != "" && !core.ValidMode(c.Mode) {
		return c, fmt.Errorf("%w: invalid access mode", core.ErrInvalid)
	}
	if c.Scope == "" {
		// An empty caller scope adopts the settings' default reference scope.
		c.Scope = d.Scope
	}
	if c.ModelID == "" {
		c.ModelID = d.ModelID
	}
	if c.ModelID == d.ModelID && c.ReasoningEffort == "" {
		c.ReasoningEffort = d.ReasoningEffort
	}
	if c.ReferenceMode == "" {
		c.ReferenceMode = d.ReferenceMode
	}
	if !c.Toolset.IsSet() {
		c.Toolset = d.Toolset
	}
	if !c.MainToolset.IsSet() {
		c.MainToolset = d.MainToolset
	}
	if len(c.Delegates) == 0 {
		c.Delegates = d.Delegates
	}
	// The engine mode is the starting point, so an empty value inherits instead
	// of clearing the ceiling. A set value narrows it and never widens it.
	mode := engine
	if d.Mode != "" {
		mode = limitMode(mode, d.Mode)
	}
	if c.Mode != "" {
		mode = limitMode(mode, c.Mode)
	}
	c.Mode = mode
	return c, nil
}

func (s sessionsService) Create(ctx context.Context, c SessionConfig, opts ...Option) (*Session, error) {
	if c.Temporary && (s.cfg.DataDir != "" || s.cfg.Store != nil || s.cfg.History != nil) {
		return nil, fmt.Errorf("%w: temporary sessions require an in-memory engine", core.ErrUnsupported)
	}
	if badBudget(c.Budget) {
		return nil, core.ErrInvalid
	}
	// Host settings are read before the transaction and only shape this new
	// session: an existing session and a running task keep their own record.
	callerMain, callerDelegates := c.MainToolset, len(c.Delegates) > 0
	selection, err := s.newSessionSelection(ctx, c, "")
	if err != nil {
		return nil, err
	}
	if c, err = mergeSession(c, selection.Config, s.cfg.Mode); err != nil {
		return nil, err
	}
	if c.ModelID == "" {
		id, err := s.sessionModel(ctx, c.Scope)
		if err != nil {
			return nil, err
		}
		c.ModelID = id
	}
	if err := s.validateSessionModel(ctx, c.ModelID, c); err != nil {
		return nil, err
	}
	allowed, err := choose(sortedRefs(s.defs), c.Toolset, nil)
	if err != nil {
		return nil, err
	}
	mainSet := c.MainToolset
	if !callerMain.IsSet() && mainSet.IsSet() {
		if mainSet, err = clampTools(mainSet, allowed); err != nil {
			return nil, err
		}
	}
	main, err := choose(allowed, mainSet, nil)
	if err != nil {
		return nil, err
	}
	if c.Scope == "" || c.Temporary || s.cfg.History != nil {
		main = slices.DeleteFunc(slices.Clone(main), func(ref core.ToolRef) bool { return isTodo(ref.Name) })
	}
	if !callerDelegates && len(c.Delegates) > 0 {
		// Settings roles only apply where delegation is actually available.
		if !containsTool(allowed, "agent_spawn") {
			c.Delegates = nil
		} else if c.Delegates, err = clampDelegates(c.Delegates, s.cfg.Mode, allowed); err != nil {
			return nil, err
		}
	}
	id, err := mutateSession(ctx, s.Engine, selection.Guard, "session.create", c, opts, func(tx Transaction, _ Option) (string, error) {
		if c.ID == "" {
			c.ID = uid()
		} else if _, err := tx.Get("sessions", c.ID); !errors.Is(err, core.ErrNotFound) {
			if err != nil {
				return "", err
			}
			return "", core.ErrConflict
		}
		if err := checkTemplate(tx, c.Prompt); err != nil {
			return "", err
		}
		roles, err := s.roles(tx, allowed, c.Delegates)
		if err != nil {
			return "", err
		}
		row := sessionRow{SessionInfo: SessionInfo{ID: c.ID, Title: c.Title, Scope: c.Scope, ModelID: c.ModelID, ReasoningEffort: c.ReasoningEffort, AccessMode: c.Mode, ReferenceMode: c.ReferenceMode, Version: 1}, Template: c.Prompt, Allowed: allowed, Main: main, Roles: roles, Budget: c.Budget, Temporary: c.Temporary, InternalHistory: s.cfg.History == nil}
		row.UnavailableRoles = selection.UnavailableRoles
		if err := put(tx, incarnationBucket, c.ID, uid()); err != nil {
			return "", err
		}
		return c.ID, put(tx, "sessions", c.ID, row)
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

func contextTokens(modelID string, anchor *core.ContextAnchor) int {
	if anchor != nil && anchor.Key == modelID && anchor.Actual > 0 {
		return anchor.Actual
	}
	return 0
}

// A session can only use the exact tool revisions it was granted.
func (e *Engine) sessionToolsAvailable(row sessionRow) bool {
	for _, ref := range row.Allowed {
		if _, ok := e.defs[ref]; !ok {
			return false
		}
	}
	return true
}

func (s sessionsService) Get(ctx context.Context, id string) (*Session, error) {
	var x sessionRow
	err := s.store.View(ctx, func(r Reader) error {
		var err error
		x, err = sessionView(r, id)
		if err != nil {
			return err
		}
		x.AccessMode, err = scopedMode(r, x.Scope, limitMode(s.cfg.Mode, x.AccessMode))
		return err
	})
	if err != nil {
		return nil, err
	}
	if !x.InternalHistory && s.cfg.History == nil {
		return nil, fmt.Errorf("%w: history adapter missing", core.ErrUnsupported)
	}
	return &Session{SessionInfo: s.sessionInfo(x), e: s.Engine}, nil
}

func (s sessionsService) List(ctx context.Context, scope string, p Page) (PageOf[SessionInfo], error) {
	var page PageOf[SessionInfo]
	err := s.store.View(ctx, func(r Reader) error {
		var err error
		if sql, ok := r.(sqlReader); ok {
			page, err = sql.sessionIndex(s.Engine, scope, p)
		} else {
			xs, readErr := r.List("sessions")
			if readErr != nil {
				return readErr
			}
			var out []SessionInfo
			for id, data := range xs {
				x := sessionFromBytes(id, data)
				if scope == "" || x.Scope == scope {
					out = append(out, s.sessionInfo(x))
				}
			}
			sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
			page, err = pageOf(out, p)
		}
		if err != nil {
			return err
		}
		// One grant lookup per scope, in the same snapshot as the index.
		ceilings := map[string]core.AccessMode{}
		for i := range page.Items {
			x := &page.Items[i]
			mode, ok := ceilings[x.Scope]
			if !ok {
				mode, err = scopedMode(r, x.Scope, s.cfg.Mode)
				if err != nil {
					return err
				}
				ceilings[x.Scope] = mode
			}
			x.AccessMode = limitMode(mode, x.AccessMode)
		}
		return nil
	})
	return page, err
}

func (s sessionsService) Delete(ctx context.Context, id string, opts ...Option) (Receipt, error) {
	return mutate(ctx, s.Engine, "session.delete", id, opts, func(tx Transaction, o Option) (Receipt, error) {
		row, err := deletionSession(tx, id)
		if err != nil {
			return Receipt{}, err
		}
		if err = requireVersion(o, row.Version); err != nil {
			return Receipt{}, err
		}
		// The same occupancy check guards a confirmed batch delete, so a host
		// cannot remove a session through the single-session API while a run,
		// a decision, a subtask or a background job still owns it.
		reason, err := sessionWork(tx, row)
		if err != nil {
			return Receipt{}, err
		}
		if reason != "" {
			return Receipt{}, fmt.Errorf("%w: %s", core.ErrBusy, reason)
		}
		if err = purgeSession(tx, id); err != nil {
			return Receipt{}, err
		}
		return receipt(id, "Deleted", row.Version+1), tx.Delete("sessions", id)
	})
}

func (e *Engine) history(ctx context.Context, s sessionRow) ([]core.Message, error) {
	if !s.InternalHistory {
		if e.cfg.History == nil {
			return nil, core.ErrUnsupported
		}
		xs, err := e.cfg.History.Messages(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		return (core.History{Messages: xs}).Clone().Messages, nil
	}
	msgs, err := read[[]core.Message](ctx, e, "messages", s.ID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil
	}
	return msgs, err
}

func (s *Session) Messages(ctx context.Context, p Page) (PageOf[core.Message], error) {
	if st, ok := s.e.store.(*recordStore); ok && st.db != nil && st.db.Root != nil {
		var page PageOf[core.Message]
		var external bool
		err := st.View(ctx, func(r Reader) error {
			row, err := sessionView(r, s.ID)
			if err != nil {
				return err
			}
			if !row.InternalHistory {
				external = true
				return nil
			}
			page, err = r.(sqlReader).messagePage(s.ID, p)
			return err
		})
		if !external || err != nil {
			return page, err
		}
	}
	var row sessionRow
	err := s.e.store.View(ctx, func(r Reader) error {
		var err error
		row, err = sessionView(r, s.ID)
		return err
	})
	if err != nil {
		return PageOf[core.Message]{}, err
	}
	xs, err := s.e.history(ctx, row)
	if err != nil {
		return PageOf[core.Message]{}, err
	}
	return pageOf(xs, p)
}

func markMessage(m *core.Message, id string, n int64, seq int64) {
	if m.ID == "" {
		m.ID = uid()
	}
	m.Seq = n
	m.ForkPoint = core.ForkPoint{SessionID: id, MessageID: m.ID, MessageVersion: 1, EventSeq: seq}
}

func (s *Session) Fork(ctx context.Context, point core.ForkPoint, opts ...Option) (*Session, error) {
	if s.HistoryOnly {
		return nil, ErrHistoryOnly
	}
	if point.SessionID != s.ID || (point.MessageID == "" && point.CheckpointID == "") {
		return nil, core.ErrInvalid
	}
	row, err := read[sessionRow](ctx, s.e, "sessions", s.ID)
	if err != nil {
		return nil, err
	}
	history, err := s.e.history(ctx, row)
	if err != nil {
		return nil, err
	}
	id, err := mutate(ctx, s.e, "session.fork", point, opts, func(tx Transaction, o Option) (string, error) {
		current, err := s.e.executableSession(tx, s.ID)
		if err != nil {
			return "", err
		}
		if row.Version != current.Version || (o.version != 0 && o.version != current.Version) {
			return "", core.ErrConflict
		}
		branch, err := branchHistory(tx, s.ID, history, point)
		if err != nil {
			return "", err
		}
		next := current
		next.ParentID, next.ForkAt = s.ID, point
		next.AccessMode = limitMode(s.e.cfg.Mode, current.AccessMode)
		next.ID = uid()
		next.Version = 1
		next.Busy = ""
		next.ContextAnchor = nil
		next.Seq = int64(len(branch.Messages))
		next.InternalHistory = true
		xs := branch.Messages
		for i := range xs {
			xs[i].ForkPoint.SessionID = next.ID
			next.Seq = max(next.Seq, xs[i].Seq)
		}
		var prev historyBoundary
		for _, mark := range branch.Compactions {
			prev, err = recordCompaction(tx, next.ID, xs[:mark.Count], prev, mark)
			if err != nil {
				return "", err
			}
			if mark.ArchiveRef != "" {
				// The branch inherits the exact immutable archive. Retain it
				// across parent deletion without widening scope visibility.
				if err = retainArchive(tx, next.ID, mark.ArchiveRef); err != nil {
					return "", err
				}
			}
		}
		if err := put(tx, "sessions", next.ID, next); err != nil {
			return "", err
		}
		if err := put(tx, incarnationBucket, next.ID, uid()); err != nil {
			return "", err
		}
		if err := put(tx, "messages", next.ID, xs); err != nil {
			return "", err
		}
		if log, logErr := get[[]approvalUserInputRecord](tx, "user_inputs:"+s.ID, "log"); logErr == nil {
			kept := make([]approvalUserInputRecord, 0, len(log))
			for _, entry := range log {
				if entry.Seq <= next.Seq {
					kept = append(kept, entry)
				}
			}
			if len(kept) > 0 {
				if err := put(tx, "user_inputs:"+next.ID, "log", kept); err != nil {
					return "", err
				}
			}
		} else if !errors.Is(logErr, core.ErrNotFound) {
			return "", logErr
		}
		return next.ID, nil
	})
	if err != nil {
		return nil, err
	}
	return s.e.Sessions().Get(ctx, id)
}

// SetApprovalModel sets this session's approval-review model override. An
// empty model ID clears the override, so review resolution falls back to the
// global approval binding. A change of effective reviewer invalidates pending
// decisions. Earlier audit records keep their original model and evidence.
func (s *Session) SetApprovalModel(ctx context.Context, modelID string, opts ...Option) (Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.HistoryOnly {
		return Receipt{}, ErrHistoryOnly
	}
	policy := s.e.cfg.SessionPolicy
	var guard SessionGuard
	if policy != nil {
		if _, remote := s.e.cfg.Runner.(fixedRunner); remote || ctx.Value(childIdentity{}) != nil {
			return Receipt{}, core.ErrDenied
		}
		var err error
		guard, err = policy.ReviewerGuard(s.Scope, modelID)
		if err != nil {
			return Receipt{}, err
		}
	}
	if modelID != "" {
		if _, err := s.e.resolveModel(ctx, modelID); err != nil {
			return Receipt{}, err
		}
	}
	rec, err := mutateSession(ctx, s.e, guard, "session.approval_model", []string{s.ID, modelID}, opts, func(tx Transaction, o Option) (Receipt, error) {
		var row sessionRow
		var err error
		if policy != nil {
			row, err = s.idleOptionsSession(tx, o)
		} else {
			row, err = s.e.executableSession(tx, s.ID)
			if err == nil {
				err = requireVersion(o, row.Version)
			}
		}
		if err != nil {
			return Receipt{}, err
		}
		if row.ApprovalModelID != modelID {
			row.ApprovalModelID = modelID
			row.ApprovalModelRevision++
		}
		row.Version++
		if err = put(tx, "sessions", row.ID, row); err != nil {
			return Receipt{}, err
		}
		return receipt(row.ID, "Applied", row.Version), nil
	})
	if err == nil && rec.Version > s.Version {
		s.Version, s.ApprovalModelID = rec.Version, modelID
	}
	return rec, err
}

func (s *Session) Chat(ctx context.Context, text string, opts ...Option) (RunResult, error) {
	r, err := s.Send(ctx, text, opts...)
	if err != nil {
		return RunResult{}, err
	}
	return s.e.waitRun(ctx, r.ID, true)
}

func (s *Session) Send(ctx context.Context, text string, opts ...Option) (Run, error) {
	return s.SendParts(ctx, []core.Part{{Kind: "text", Text: text}}, opts...)
}

func (s *Session) SendParts(ctx context.Context, parts []core.Part, opts ...Option) (Run, error) {
	return s.send(ctx, parts, false, opts)
}

func (s *Session) send(ctx context.Context, parts []core.Part, summaryOnly bool, opts []Option) (Run, error) {
	return s.sendWithUploads(ctx, parts, nil, nil, summaryOnly, opts)
}

func (s *Session) sendWithUploads(ctx context.Context, parts []core.Part, uploads map[int]sessionImage, userText *string, summaryOnly bool, opts []Option) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.HistoryOnly {
		return Run{}, ErrHistoryOnly
	}
	var text strings.Builder
	hasImage := false
	for i, p := range parts {
		switch p.Kind {
		case "text":
			text.WriteString(p.Text)
		case "image":
			hasImage = true
			if _, uploaded := uploads[i]; !uploaded && p.Ref == "" {
				return Run{}, core.ErrInvalid
			}
		default:
			return Run{}, core.ErrInvalid
		}
	}
	if !summaryOnly && strings.TrimSpace(text.String()) == "" && !hasImage {
		return Run{}, core.ErrInvalid
	}
	e := s.e
	var start bool
	var nextVer int64
	kind := "run.send"
	if summaryOnly {
		kind = "context.compact"
	}
	userBytes, err := uploadTextBytes(text.String(), userText)
	if err != nil {
		return Run{}, err
	}
	input := []any{s.ID, parts, userBytes}
	if len(uploads) != 0 {
		input = append(input, uploads)
	}
	r, err := mutate(ctx, e, kind, input, opts, func(tx Transaction, o Option) (Run, error) {
		x, err := e.executableSession(tx, s.ID)
		if err != nil {
			return Run{}, err
		}
		if x.Busy != "" {
			return Run{}, core.ErrBusy
		}
		if summaryOnly {
			if err := requireVersion(o, x.Version); err != nil {
				return Run{}, err
			}
			if x.InternalHistory && x.Seq == 0 {
				return Run{}, core.ErrNotFound
			}
		}
		ver := o.version
		if ver == 0 {
			ver = s.Version
		}
		if ver != x.Version {
			return Run{}, core.ErrConflict
		}
		for _, p := range parts {
			if p.Kind == "image" && p.Ref != "" {
				if err := validateArtifact(tx, p.Ref, x.Scope, x.ID); err != nil {
					return Run{}, err
				}
			}
		}
		for _, p := range o.plans {
			if _, ok := x.Roles[p.Role]; !ok {
				return Run{}, unavailableRole(x, p.Role)
			}
		}
		run := runRow{Run: Run{ID: uid(), SessionID: x.ID, TaskID: uid(), State: "Running", Version: 1}, ModelID: x.ModelID, Limits: x.Budget, Started: now(), Plans: o.plans, Key: o.key}
		run.UserTextBytes = userBytes
		run.Input = core.Message{ID: uid(), RunID: run.ID, Role: "user", Text: text.String(), Parts: parts}
		mode, err := scopedMode(tx, x.Scope, limitMode(e.cfg.Mode, x.AccessMode))
		if err != nil {
			return Run{}, err
		}
		t := taskRow{Started: run.Started, Task: Task{ID: run.TaskID, RunID: run.ID, Goal: text.String(), State: "Running", Version: 1}, SessionID: x.ID, Scope: x.Scope, ModelID: x.ModelID, Template: x.Template, Mode: mode, Tools: x.Main, MaxSteps: e.cfg.MaxSteps, Role: "main", Attempt: 1}
		t.ReasoningEffort = x.ReasoningEffort
		if len(uploads) != 0 {
			// A host preflights vision for the model pinned to this handle.
			if x.Scope != s.Scope || x.ModelID != s.ModelID {
				return Run{}, core.ErrConflict
			}
			run.Input.Parts, err = storeImages(tx, t, parts, uploads)
			if err != nil {
				return Run{}, err
			}
		}
		if summaryOnly {
			t.SummaryOnly = true
			t.Tools = nil
			run.Input = core.Message{}
		}
		x.Busy = run.ID
		if !summaryOnly {
			x.Version++
		}
		if err = put(tx, "sessions", x.ID, x); err != nil {
			return Run{}, err
		}
		if err = put(tx, "tasks", t.ID, t); err != nil {
			return Run{}, err
		}
		if e.owner != nil {
			if err = put(tx, "run_owners", run.ID, e.owner.ID); err != nil {
				return Run{}, err
			}
		}
		if err = emit(tx, &run, Event{Kind: "run.started", TaskID: t.ID}); err != nil {
			return Run{}, err
		}
		start = true
		nextVer = x.Version
		return run.Run, nil
	})
	if err != nil {
		return Run{}, err
	}
	if start {
		s.Version = nextVer
		e.launch(r.TaskID)
	}
	return r, nil
}
