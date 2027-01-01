package app

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/app/internal/store/ent/event"
	"github.com/superquail/quailharness/app/internal/store/ent/message"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
	"github.com/superquail/quailharness/app/internal/store/ent/session"
	"github.com/superquail/quailharness/app/internal/store/ent/usagerecord"
	"github.com/superquail/quailharness/core"
)

// Keep the scoped Ent client private, including in a View callback.
type sqlReader struct{ tx *store.Tx }

type sqlTx struct{ sqlReader }

func structured(bucket string) bool {
	b, _, _ := strings.Cut(bucket, ":")
	switch b {
	case "sessions", "messages", "runs", "events", "usage_records":
		return true
	}
	return false
}

// Entries are already in domain form. Only the public byte-oriented Store
// boundary needs to encode them again.
type domainEntry struct {
	key   string
	value any
}

func domainRows[T any](r Reader, b string, key *string) ([]T, bool, error) {
	reader, ok := r.(interface {
		lookup(string, *string) ([]domainEntry, error)
	})
	if !ok || !structured(b) {
		return nil, false, nil
	}
	entries, err := reader.lookup(b, key)
	if err != nil {
		return nil, true, err
	}
	out := make([]T, 0, len(entries))
	for _, entry := range entries {
		value, ok := entry.value.(T)
		if !ok {
			if ev, isEvent := entry.value.(eventRecord); isEvent {
				value, ok = any(ev.Event).(T)
			}
			// Other projections use the public Reader contract.
			if !ok {
				return nil, false, nil
			}
		}
		out = append(out, value)
	}
	return out, true, nil
}

func (r sqlReader) Get(bucket, key string) ([]byte, error) {
	if !structured(bucket) {
		data, ok, err := r.tx.RecordGet(bucket, key)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, core.ErrNotFound
		}
		return data, nil
	}
	entries, err := r.lookup(bucket, &key)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, core.ErrNotFound
	}
	return json.Marshal(entries[0].value)
}

func (r sqlReader) List(bucket string) (map[string][]byte, error) {
	if !structured(bucket) {
		return r.tx.RecordList(bucket)
	}
	entries, err := r.lookup(bucket, nil)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		data, err := json.Marshal(entry.value)
		if err != nil {
			return nil, err
		}
		out[entry.key] = data
	}
	return out, nil
}

func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func decodeState(data []byte, v any) error {
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, v)
}

func (r sqlReader) lookup(bucket string, key *string) ([]domainEntry, error) {
	ctx, c := r.tx.Ctx, r.tx.Client
	var out []domainEntry
	b, arg, _ := strings.Cut(bucket, ":")
	switch b {
	case "sessions":
		q := c.Session.Query()
		if key != nil {
			q.Where(session.IDEQ(*key))
		}
		rows, err := q.Order(session.ByID()).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			var s sessionRow
			if err := decodeState(row.RuntimeState, &s); err != nil {
				return nil, err
			}
			s.SessionInfo = SessionInfo{UpdatedAt: row.UpdatedAt.UTC(), ID: row.ID, Scope: row.Scope, Title: row.Title, ModelID: row.ModelID, ApprovalModelID: s.ApprovalModelID, ReasoningEffort: s.ReasoningEffort, ReferenceMode: s.ReferenceMode, Version: row.ControlVersion}
			s.ParentID, s.AccessMode, s.Temporary = stringValue(row.ParentID), core.AccessMode(row.AccessMode), row.Temporary
			out = append(out, domainEntry{row.ID, s})
		}
	case "messages":
		q := c.Message.Query()
		if key != nil {
			q.Where(message.SessionIDEQ(*key))
		}
		rows, err := q.Order(message.BySessionID(), message.BySeq(), message.ByID()).All(ctx)
		if err != nil {
			return nil, err
		}
		for len(rows) > 0 {
			sid := rows[0].SessionID
			if r.tx.Root != nil {
				n := 1
				for n < len(rows) && rows[n].SessionID == sid {
					n++
				}
				xs, err := r.indexedMessages(sid, rows[:n])
				if err != nil {
					return nil, err
				}
				out = append(out, domainEntry{sid, xs})
				rows = rows[n:]
				continue
			}
			var messages []core.Message
			for len(rows) > 0 && rows[0].SessionID == sid {
				row := rows[0]
				rows = rows[1:]
				var m core.Message
				if err := json.Unmarshal(row.Body, &m); err != nil {
					return nil, err
				}
				m.Seq, m.Role, m.ForkPoint.MessageVersion = row.Seq, row.Role, row.Revision
				messages = append(messages, m)
			}
			out = append(out, domainEntry{sid, messages})
		}
	case "runs":
		q := c.Run.Query()
		if key != nil {
			q.Where(run.IDEQ(*key))
		}
		rows, err := q.Order(run.ByID()).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			var v runRow
			if err := decodeState(row.RuntimeState, &v); err != nil {
				return nil, err
			}
			v.ID, v.SessionID, v.Key = row.ID, row.SessionID, stringValue(row.RequestKey)
			v.State, v.ModelID, v.Version = row.State, row.ModelID, row.ControlVersion
			if key != nil && len(v.Transcript) > 0 {
				if err := r.hydrate(&v); err != nil {
					return nil, err
				}
			}
			if row.StartedAt != nil {
				v.Started = row.StartedAt.UTC()
			}
			out = append(out, domainEntry{row.ID, v})
		}
	case "events":
		q := c.Event.Query().Where(event.RunIDEQ(arg))
		if key != nil {
			seq, err := strconv.ParseInt(*key, 10, 64)
			if err != nil || fmt.Sprintf("%020d", seq) != *key {
				return nil, nil
			}
			q.Where(event.SeqEQ(seq))
		}
		rows, err := q.Order(event.BySeq()).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			var ev eventRecord
			if err := decodeState(row.Payload, &ev); err != nil {
				return nil, err
			}
			ev.ID, ev.RunID, ev.Seq, ev.Kind, ev.Persistent = row.ID, row.RunID, row.Seq, row.Kind, true
			ev.TaskID, ev.InstanceID = stringValue(row.TaskID), stringValue(row.InstanceID)
			ev.AuditOutcome, ev.DecisionReason = stringValue(row.Outcome), stringValue(row.DecisionReason)
			out = append(out, domainEntry{fmt.Sprintf("%020d", row.Seq), ev})
		}
	case "usage_records":
		q := c.UsageRecord.Query()
		if key != nil {
			q.Where(usagerecord.IDEQ(*key))
		}
		rows, err := q.Order(usagerecord.ByID()).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			var u UsageRecord
			if err := decodeState(row.Raw, &u); err != nil {
				return nil, err
			}
			u.ID, u.RunID, u.TaskID = row.ID, row.RunID, row.TaskID
			u.Provider, u.Model, u.ModelVersion = row.Provider, row.Model, stringValue(row.ModelVersion)
			u.InputTokens, u.OutputTokens = row.InputTokens, row.OutputTokens
			u.CacheReadTokens, u.CacheWriteTokens = row.CacheReadTokens, row.CacheWriteTokens
			u.UnitPriceVersion, u.CostMicroUSD, u.CostSource = stringValue(row.UnitPriceVersion), row.CostUsd, row.CostSource
			u.Outcome, u.Billable, u.ModelSwitchReason = row.Outcome, row.Billable, stringValue(row.ModelSwitchReason)
			u.CreatedAt = row.CreatedAt.UTC()
			out = append(out, domainEntry{row.ID, u})
		}
	}
	return out, nil
}

func (t sqlTx) Delete(bucket, key string) error {
	ctx, c := t.tx.Ctx, t.tx.Client
	b, arg, _ := strings.Cut(bucket, ":")
	var err error
	switch b {
	case "sessions":
		if err := c.Session.Update().Where(session.ParentIDEQ(key)).ClearParentID().AddVersion(1).Exec(ctx); err != nil {
			return err
		}
		_, err = c.Session.Delete().Where(session.IDEQ(key)).Exec(ctx)
	case "messages":
		if t.tx.Root != nil {
			if err = t.retireTranscript(key); err != nil {
				return err
			}
		}
		_, err = c.Message.Delete().Where(message.SessionIDEQ(key)).Exec(ctx)
	case "runs":
		_, err = c.Run.Delete().Where(run.IDEQ(key)).Exec(ctx)
	case "events":
		seq, parseErr := strconv.ParseInt(key, 10, 64)
		if parseErr != nil {
			return nil
		}
		_, err = c.Event.Delete().Where(event.RunIDEQ(arg), event.SeqEQ(seq)).Exec(ctx)
	case "usage_records":
		_, err = c.UsageRecord.Delete().Where(usagerecord.IDEQ(key)).Exec(ctx)
	default:
		return t.tx.RecordDelete(bucket, key)
	}
	return err
}

func messageKey(sid string, m core.Message) string {
	if m.ID == "" {
		return fmt.Sprintf("anonymous/%s/%d", sid, m.Seq)
	}
	return "message/" + digest(raw([]string{sid, m.ID}))
}

func versionKey(key string, rev int64) string { return key + "/" + strconv.FormatInt(rev, 10) }

// Read only the session index. Never open JSONL or fetch host history.
func (r sqlReader) sessionIndex(e *Engine, scope string, p Page) (PageOf[SessionInfo], error) {
	var page PageOf[SessionInfo]
	offset, limit, err := pageBounds(p)
	if err != nil {
		return page, err
	}
	q := r.tx.Client.Session.Query()
	if scope != "" {
		q.Where(session.ScopeEQ(scope))
	}
	rows, err := r.sessionHeaders(q.Clone().Order(session.ByID()).Offset(offset).Limit(limit + 1))
	if err != nil {
		return page, err
	}
	if offset > 0 && len(rows) == 0 {
		total, err := q.Count(r.tx.Ctx)
		if err != nil {
			return page, err
		}
		if offset > total {
			return page, core.ErrInvalid
		}
	}
	if len(rows) > limit {
		rows = rows[:limit]
		page.Next = strconv.Itoa(offset + limit)
	}
	for _, row := range rows {
		page.Items = append(page.Items, e.sessionInfo(row.view()))
	}
	return page, nil
}
