package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// SourceGrant pins one managed resource. SourceSessionID is required for messages,
// which can have the same logical ID in a fork. Purpose is checked on every read.
type SourceGrant struct {
	ID, SessionID, SourceSessionID, Kind, Ref, Revision, Purpose string
	Version                                                      int64
	Revoked                                                      bool
}

func sourceData(r Reader, target sessionRow, g SourceGrant) ([]byte, string, error) {
	switch g.Kind {
	case "artifact":
		a, err := artifactByRef(r, g.Ref)
		if err != nil {
			return nil, "", err
		}
		if !a.accessible(taskRow{Scope: target.Scope, SessionID: target.ID}) {
			return nil, "", core.ErrDenied
		}
		data, err := r.Get("artifact_data", a.ID)
		if err != nil {
			return nil, "", err
		}
		if digest(data) != a.Digest {
			return nil, "", core.ErrConflict
		}
		return data, a.Ref, nil
	case "memory":
		m, err := get[memoryRow](r, "memory", g.Ref)
		if err != nil {
			return nil, "", err
		}
		if !m.visible(taskRow{Scope: target.Scope, SessionID: target.ID}) {
			return nil, "", core.ErrDenied
		}
		return []byte(m.Text), versionKey(m.ID, m.Version), nil
	case "message":
		s, err := get[sessionRow](r, "sessions", g.SourceSessionID)
		if err != nil {
			return nil, "", err
		}
		if target.ID != s.ID && (target.Scope == "" || s.Scope != target.Scope) {
			return nil, "", core.ErrDenied
		}
		if !s.InternalHistory {
			return nil, "", core.ErrUnsupported
		}
		xs, err := get[[]core.Message](r, "messages", s.ID)
		if err != nil {
			return nil, "", err
		}
		for _, m := range xs {
			if m.ID == g.Ref {
				return []byte(m.Text), versionKey(s.ID, m.ForkPoint.MessageVersion), nil
			}
		}
		return nil, "", core.ErrNotFound
	}
	return nil, "", core.ErrInvalid
}

func (e *Engine) GrantSource(ctx context.Context, g SourceGrant, opts ...Option) (SourceGrant, error) {
	if g.ID != "" || g.Revoked || g.Version != 0 || strings.TrimSpace(g.Purpose) == "" || g.Ref == "" {
		return SourceGrant{}, core.ErrInvalid
	}
	return mutate(ctx, e, "source.grant", g, opts, func(tx Transaction, o Option) (SourceGrant, error) {
		s, err := get[sessionRow](tx, "sessions", g.SessionID)
		if err != nil {
			return SourceGrant{}, err
		}
		if s.Temporary {
			return SourceGrant{}, core.ErrDenied
		}
		if o.version > 0 && o.version != s.Version {
			return SourceGrant{}, core.ErrConflict
		}
		_, rev, err := sourceData(tx, s, g)
		if err != nil {
			return SourceGrant{}, err
		}
		if g.Revision != "" && g.Revision != rev {
			return SourceGrant{}, core.ErrConflict
		}
		id := digest(raw([]string{s.ID, g.Kind, g.Ref, rev}))
		if prior, er := get[SourceGrant](tx, "sources", id); er == nil {
			if prior.Purpose != g.Purpose || prior.Revoked {
				return SourceGrant{}, core.ErrConflict
			}
			return prior, nil
		} else if !errors.Is(er, core.ErrNotFound) {
			return SourceGrant{}, er
		}
		g.ID = id
		g.Revision = rev
		g.Version = 1
		return g, put(tx, "sources", id, g)
	})
}

func (e *Engine) Sources(ctx context.Context, sessionID string) (out []SourceGrant, err error) {
	err = e.store.View(ctx, func(r Reader) error {
		if _, err := get[sessionRow](r, "sessions", sessionID); err != nil {
			return err
		}
		all, err := rows[SourceGrant](r, "sources")
		if err != nil {
			return err
		}
		for _, g := range all {
			if g.SessionID == sessionID && !g.Revoked {
				out = append(out, g)
			}
		}
		slices.SortFunc(out, func(a, b SourceGrant) int { return strings.Compare(a.ID, b.ID) })
		return nil
	})
	return
}

func (e *Engine) ReadSource(ctx context.Context, sessionID, id, purpose string) (data []byte, err error) {
	err = e.store.View(ctx, func(r Reader) error {
		g, er := get[SourceGrant](r, "sources", id)
		if er != nil {
			return er
		}
		if g.Revoked || g.Purpose != purpose || g.SessionID != sessionID {
			return core.ErrDenied
		}
		s, er := get[sessionRow](r, "sessions", sessionID)
		if er != nil {
			return er
		}
		b, rev, er := sourceData(r, s, g)
		if er != nil {
			return er
		}
		if g.Revision != rev {
			return core.ErrConflict
		}
		data = b
		return nil
	})
	return
}

func (e *Engine) RevokeSource(ctx context.Context, id string, opts ...Option) (Receipt, error) {
	return mutate(ctx, e, "source.revoke", id, opts, func(tx Transaction, o Option) (Receipt, error) {
		g, err := get[SourceGrant](tx, "sources", id)
		if err != nil {
			return Receipt{}, err
		}
		if err = requireVersion(o, g.Version); err != nil {
			return Receipt{}, err
		}
		if g.Revoked {
			return Receipt{}, core.ErrConflict
		}
		g.Revoked = true
		g.Version++
		return receipt(id, "Revoked", g.Version), put(tx, "sources", id, g)
	})
}

// EditMessage creates a text revision. Run results and existing forks remain
// snapshots of what was actually submitted. Host-owned transcripts are edited
// by their owner. Expect is the message revision, not the session version.
func (e *Engine) EditMessage(ctx context.Context, sessionID, messageID, text string, opts ...Option) (Receipt, error) {
	if strings.TrimSpace(text) == "" || messageID == "" {
		return Receipt{}, core.ErrInvalid
	}
	return mutate(ctx, e, "message.edit", []string{sessionID, messageID, text}, opts, func(tx Transaction, o Option) (Receipt, error) {
		s, err := e.executableSession(tx, sessionID)
		if err != nil {
			return Receipt{}, err
		}
		if !s.InternalHistory {
			return Receipt{}, core.ErrUnsupported
		}
		if s.Busy != "" {
			return Receipt{}, core.ErrBusy
		}
		xs, err := get[[]core.Message](tx, "messages", sessionID)
		if err != nil {
			return Receipt{}, err
		}
		idx := slices.IndexFunc(xs, func(m core.Message) bool { return m.ID == messageID })
		if idx < 0 {
			return Receipt{}, core.ErrNotFound
		}
		m := &xs[idx]
		if err = requireVersion(o, m.ForkPoint.MessageVersion); err != nil {
			return Receipt{}, err
		}
		if m.Role != "user" || slices.ContainsFunc(m.Parts, func(p core.Part) bool { return p.Kind != "text" }) {
			return Receipt{}, core.ErrDenied
		}
		prior := *m
		m.ForkPoint.MessageVersion++
		m.Text = text
		m.Parts = []core.Part{{Kind: "text", Text: text}}
		var revision any = prior
		if local, ok := tx.(sqlTx); ok && local.tx.Root != nil {
			row, er := local.tx.Client.Message.Get(ctx, messageKey(sessionID, prior))
			if er != nil {
				return Receipt{}, er
			}
			var ref lineRef
			if er = decode(row.Body, &ref); er != nil {
				return Receipt{}, er
			}
			revision = ref
		}
		if err = put(tx, "revisions:"+sessionID, versionKey(m.ID, o.version), revision); err != nil {
			return Receipt{}, err
		}
		if err = put(tx, "messages", sessionID, xs); err != nil {
			return Receipt{}, err
		}
		// A compacted prefix is immutable. Invalidate stale checkpoints rather
		// than silently applying them to a different revision.
		if err = rewindCompactions(tx, sessionID, idx); err != nil {
			return Receipt{}, err
		}
		// An edited transcript is no longer an extension of the measured context.
		s.ContextAnchor = nil
		s.Version++
		if err = put(tx, "sessions", sessionID, s); err != nil {
			return Receipt{}, err
		}
		return receipt(messageKey(sessionID, *m), "Revised", m.ForkPoint.MessageVersion), nil
	})
}

// eventRecord stores Event alongside its audit/decision summary in events:<runID>.
type eventRecord struct {
	Event
	AuditOutcome   string `json:"audit_outcome,omitempty"`
	DecisionReason string `json:"decision_reason,omitempty"`
}

// AuditEntry carries no raw input, credentials, tool arguments or output.
type AuditEntry struct {
	EventID, RunID, Action, Outcome, Reason string
	Seq                                     int64
}

func (e *Engine) Audit(ctx context.Context, runID string, p Page) (PageOf[AuditEntry], error) {
	return e.auditPage(ctx, runID, p, false)
}

func (e *Engine) Decisions(ctx context.Context, runID string, p Page) (PageOf[AuditEntry], error) {
	return e.auditPage(ctx, runID, p, true)
}

func (e *Engine) auditPage(ctx context.Context, runID string, p Page, decisions bool) (PageOf[AuditEntry], error) {
	var a []AuditEntry
	err := e.store.View(ctx, func(r Reader) error {
		if _, err := get[runRow](r, "runs", runID); err != nil {
			return err
		}
		events, err := rows[eventRecord](r, "events:"+runID)
		if err != nil {
			return err
		}
		for _, ev := range events {
			if decisions {
				if ev.DecisionReason == "" {
					continue
				}
				a = append(a, AuditEntry{ev.ID, runID, ev.Kind, "", ev.DecisionReason, ev.Seq})
			} else {
				a = append(a, AuditEntry{ev.ID, runID, ev.Kind, ev.AuditOutcome, "", ev.Seq})
			}
		}
		return nil
	})
	if err != nil {
		return PageOf[AuditEntry]{}, err
	}
	return pageOf(a, p)
}

func classifyEvent(tx Reader, ev Event) (outcome, decision string, err error) {
	_, outcome, _ = strings.Cut(ev.Kind, ".")
	switch {
	case strings.HasPrefix(ev.Kind, "approval."):
		decision = "approval " + outcome
	case strings.HasPrefix(ev.Kind, "tool."):
		decision = "tool " + outcome
		var id string
		if decode(ev.Data, &id) == nil && id != "" {
			call, er := get[callRow](tx, "tool_calls", id)
			if er == nil {
				decision = fmt.Sprintf("%s %s", call.Call.Tool.Name, call.Result.State)
				outcome = call.Result.State
			} else if !errors.Is(er, core.ErrNotFound) {
				return "", "", er
			}
		}
	case ev.Kind == "agent.rejected", ev.Kind == "budget.changed", ev.Kind == "model.switched":
		decision = ev.Kind
	}
	return outcome, decision, nil
}
