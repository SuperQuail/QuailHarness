package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/app/internal/store/ent/event"
	"github.com/superquail/quailharness/app/internal/store/ent/message"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
	"github.com/superquail/quailharness/app/internal/store/ent/session"
	"github.com/superquail/quailharness/app/internal/store/ent/usagerecord"
	"github.com/superquail/quailharness/core"
)

// Public Store calls arrive as bytes. App's own writes already have the
// domain type, so they do not need a JSON round trip.
func domainValue[T any](v any) (T, error) {
	var zero T
	switch x := v.(type) {
	case T:
		return x, nil
	case *T:
		if x != nil {
			return *x, nil
		}
	case []byte:
		var value *T
		if err := json.Unmarshal(x, &value); err != nil {
			return zero, fmt.Errorf("%w: %v", core.ErrInvalid, err)
		}
		if value != nil {
			return *value, nil
		}
		if _, ok := any(zero).([]core.Message); ok {
			return zero, nil
		}
	}
	return zero, fmt.Errorf("%w: expected %T", core.ErrInvalid, zero)
}

func (t sqlTx) Put(bucket, key string, data []byte) error {
	if !structured(bucket) {
		return t.tx.RecordPut(bucket, key, data)
	}
	return t.write(bucket, key, data)
}

// Use an ID-scoped update before insert. A conflict on any other unique
// index (e.g. run_id + seq) must fail, never overwrite another entity.
func saveEntity[M any](ctx context.Context, update interface {
	Mutation() M
	Save(context.Context) (int, error)
}, create interface {
	Mutation() M
	Exec(context.Context) error
}, set func(M)) error {
	set(update.Mutation())
	if n, err := update.Save(ctx); err != nil || n != 0 {
		return err
	}
	set(create.Mutation())
	return create.Exec(ctx)
}

func optionalString(s string, set func(string), clear func()) {
	if s == "" {
		clear()
	} else {
		set(s)
	}
}

func optionalValue[T any](p *T, set func(T), clear func()) {
	if p == nil {
		clear()
	} else {
		set(*p)
	}
}

func (t sqlTx) write(bucket, key string, value any) error {
	b, arg, _ := strings.Cut(bucket, ":")
	ctx, c := t.tx.Ctx, t.tx.Client
	switch b {
	case "sessions":
		s, err := domainValue[sessionRow](value)
		if err != nil {
			return err
		}
		if t.tx.Root != nil && s.InternalHistory && s.Version == 1 {
			if _, err = t.ensureTranscript(s); err != nil {
				return err
			}
		}
		state, err := json.Marshal(struct {
			ForkAt                core.ForkPoint
			Busy                  string
			Template              TemplateRef
			Allowed, Main         []core.ToolRef
			Roles                 map[string]role
			Budget                Budget
			ApprovalModelID       string
			ApprovalModelRevision int64
			ReasoningEffort       string `json:"reasoningEffort,omitempty"`
			ReferenceMode         string
			InternalHistory       bool
			Seq                   int64
			ContextAnchor         *core.ContextAnchor
		}{
			ForkAt: s.ForkAt, Busy: s.Busy, Template: s.Template, Allowed: s.Allowed, Main: s.Main,
			Roles: s.Roles, Budget: s.Budget, ApprovalModelID: s.ApprovalModelID,
			ApprovalModelRevision: s.ApprovalModelRevision,
			ReasoningEffort:       s.ReasoningEffort,
			InternalHistory:       s.InternalHistory, Seq: s.Seq, ReferenceMode: s.ReferenceMode,
			ContextAnchor: s.ContextAnchor,
		})
		if err != nil {
			return err
		}
		return saveEntity(ctx, c.Session.Update().Where(session.IDEQ(key)).AddVersion(1), c.Session.Create().SetID(key), func(m *ent.SessionMutation) {
			m.SetScope(s.Scope)
			optionalString(s.ParentID, m.SetParentID, m.ClearParentID)
			m.SetTitle(s.Title)
			m.SetModelID(s.ModelID)
			m.SetAccessMode(string(s.AccessMode))
			m.SetControlVersion(max(1, s.Version))
			m.SetTemporary(s.Temporary)
			m.SetRuntimeState(state)
		})
	case "messages":
		msgs, err := domainValue[[]core.Message](value)
		if err != nil {
			return err
		}
		return t.writeMessages(key, msgs)
	case "runs":
		r, err := domainValue[runRow](value)
		if err != nil {
			return err
		}
		var scope string
		if r.SessionID != "" {
			owner, err := c.Session.Query().Where(session.IDEQ(r.SessionID)).Select(session.FieldScope).Only(ctx)
			if err != nil && !ent.IsNotFound(err) {
				return err
			}
			if owner != nil {
				scope = owner.Scope
			}
		}
		if len(r.Transcript) > 0 {
			r.Input.Text, r.Input.Parts = "", nil
			r.Result.Message, r.Result.Text = nil, ""
		}
		state, err := json.Marshal(struct {
			Transcript                     []lineRef
			TaskID, WaitReason, ApprovalID string
			Cursor                         int64
			Input                          core.Message
			UserTextBytes                  *int               `json:",omitempty"`
			ApprovalProgress               *approval.Progress `json:",omitempty"`
			FailedInputs                   []string           `json:",omitempty"`
			UserStopped                    bool               `json:",omitempty"`
			Timeline                       []timelineAppend   `json:",omitempty"`
			Limits                         Budget
			Reserved                       usageHold
			Plans                          []plan
			Rejected                       []string
			RejectedPlans                  map[int]string
			QuestionID, ModelSwitchReason  string
			ModelResponded                 bool `json:",omitempty"`
			ChildConversation              bool `json:",omitempty"`
			Result                         RunResult
		}{
			Transcript: r.Transcript, TaskID: r.TaskID, WaitReason: r.WaitReason, ApprovalID: r.ApprovalID, Cursor: r.Cursor,
			Input: r.Input, UserTextBytes: r.UserTextBytes, FailedInputs: r.FailedInputs, ApprovalProgress: r.ApprovalProgress, UserStopped: r.UserStopped, Timeline: r.Timeline, Limits: r.Limits, Reserved: r.Reserved, Plans: r.Plans, Rejected: r.Rejected,
			RejectedPlans: r.RejectedPlans, QuestionID: r.QuestionID, ModelSwitchReason: r.ModelSwitchReason, ModelResponded: r.ModelResponded, Result: r.Result,
			ChildConversation: r.ChildConversation,
		})
		if err != nil {
			return err
		}
		return saveEntity(ctx, c.Run.Update().Where(run.IDEQ(key)).AddVersion(1), c.Run.Create().SetID(key), func(m *ent.RunMutation) {
			m.SetSessionID(r.SessionID)
			m.SetScope(scope)
			optionalString(r.Key, m.SetRequestKey, m.ClearRequestKey)
			m.SetState(r.State)
			m.SetModelID(r.ModelID)
			m.SetControlVersion(max(1, r.Version))
			m.SetRuntimeState(state)
			if !r.Started.IsZero() {
				m.SetStartedAt(r.Started.UTC())
			}
			if terminal(r.State) {
				m.SetEndedAt(now())
			}
		})
	case "events":
		ev, err := domainValue[eventRecord](value)
		if err != nil {
			return err
		}
		if ev.ID == "" {
			ev.ID = arg + "/" + key
		}
		if ev.Seq == 0 {
			ev.Seq, err = strconv.ParseInt(key, 10, 64)
			if err != nil {
				return fmt.Errorf("%w: event key %q", core.ErrInvalid, key)
			}
		}
		payload, err := json.Marshal(struct {
			ApprovalID, TurnID string
			Version            int64
			Data               json.RawMessage
		}{ApprovalID: ev.ApprovalID, TurnID: ev.TurnID, Version: ev.Version, Data: ev.Data})
		if err != nil {
			return err
		}
		return saveEntity(ctx, c.Event.Update().Where(event.IDEQ(ev.ID)).AddVersion(1), c.Event.Create().SetID(ev.ID), func(m *ent.EventMutation) {
			m.SetRunID(arg)
			m.SetSeq(ev.Seq)
			m.SetKind(ev.Kind)
			optionalString(ev.TaskID, m.SetTaskID, m.ClearTaskID)
			optionalString(ev.InstanceID, m.SetInstanceID, m.ClearInstanceID)
			optionalString(ev.AuditOutcome, m.SetOutcome, m.ClearOutcome)
			optionalString(ev.DecisionReason, m.SetDecisionReason, m.ClearDecisionReason)
			m.SetPayload(payload)
		})
	case "usage_records":
		u, err := domainValue[UsageRecord](value)
		if err != nil {
			return err
		}
		body, err := json.Marshal(u)
		if err != nil {
			return err
		}
		create := c.UsageRecord.Create().SetID(key)
		if !u.CreatedAt.IsZero() {
			create.SetCreatedAt(u.CreatedAt.UTC())
		}
		return saveEntity(ctx, c.UsageRecord.Update().Where(usagerecord.IDEQ(key)).AddVersion(1), create, func(m *ent.UsageRecordMutation) {
			m.SetRunID(u.RunID)
			m.SetTaskID(u.TaskID)
			m.SetProvider(u.Provider)
			m.SetModel(u.Model)
			optionalString(u.ModelVersion, m.SetModelVersion, m.ClearModelVersion)
			optionalValue(u.InputTokens, m.SetInputTokens, m.ClearInputTokens)
			optionalValue(u.OutputTokens, m.SetOutputTokens, m.ClearOutputTokens)
			optionalValue(u.CacheReadTokens, m.SetCacheReadTokens, m.ClearCacheReadTokens)
			optionalValue(u.CacheWriteTokens, m.SetCacheWriteTokens, m.ClearCacheWriteTokens)
			optionalString(u.UnitPriceVersion, m.SetUnitPriceVersion, m.ClearUnitPriceVersion)
			optionalValue(u.CostMicroUSD, m.SetCostUsd, m.ClearCostUsd)
			m.SetCostSource(u.CostSource)
			m.SetOutcome(u.Outcome)
			optionalValue(u.Billable, m.SetBillable, m.ClearBillable)
			optionalString(u.ModelSwitchReason, m.SetModelSwitchReason, m.ClearModelSwitchReason)
			m.SetRaw(body)
		})
	}
	return core.ErrInvalid
}

func (t sqlTx) writeMessages(sid string, msgs []core.Message) error {
	ctx, c := t.tx.Ctx, t.tx.Client.Message
	existing, err := c.Query().Where(message.SessionIDEQ(sid)).All(ctx)
	if err != nil {
		return err
	}
	if t.tx.Root != nil {
		return t.indexMessages(sid, msgs, existing)
	}
	pending := make(map[string]*ent.Message, len(existing))
	for _, row := range existing {
		pending[row.ID] = row
	}
	for i, msg := range msgs {
		seq := msg.Seq
		if seq <= 0 {
			seq = int64(i) + 1
		}
		id := messageKey(sid, msg)
		rev := max(int64(1), msg.ForkPoint.MessageVersion)
		body, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		prev := pending[id]
		delete(pending, id)
		if prev != nil && prev.Revision == rev && prev.Seq == seq && prev.Role == msg.Role {
			// JSON columns can be returned in a different key order by the database.
			var saved core.Message
			if bytes.Equal(prev.Body, body) || (json.Unmarshal(prev.Body, &saved) == nil && reflect.DeepEqual(saved, msg)) {
				continue
			}
		}
		if prev == nil {
			err = c.Create().SetID(id).SetSessionID(sid).SetSeq(seq).SetRole(msg.Role).SetRevision(rev).SetBody(body).Exec(ctx)
		} else {
			err = c.UpdateOneID(id).SetSeq(seq).SetRole(msg.Role).SetRevision(rev).SetBody(body).AddVersion(1).Exec(ctx)
		}
		if err != nil {
			return err
		}
	}
	for id := range pending {
		if err := c.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}
