package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/app/internal/store/ent/message"
	"github.com/superquail/quailharness/core"
)

// A file generation is never reused, even if a deleted session ID is reused.
// End is the committed prefix. SQLite publishes it and the row locators in
// one transaction only after the JSONL bytes have been synced.
type transcriptHead struct {
	Project, Generation string
	End                 int64
	Last                string
	// A stable generation across appends, invalidated by replacing an indexed prefix.
	Rewrite int64 `json:",omitempty"`
}

type lineRef struct {
	Offset, Length int64
	Hash           string
}

type transcriptLine struct {
	Type      string          `json:"type"`
	Session   string          `json:"sessionId"`
	Scope     string          `json:"scope,omitempty"`
	Fork      *core.ForkPoint `json:"fork,omitempty"`
	UUID      string          `json:"uuid"`
	Parent    string          `json:"parentUuid,omitempty"`
	Timestamp time.Time       `json:"timestamp"`
	Message   *core.Message   `json:"message,omitempty"`
}

func (h transcriptHead) path() (string, error) {
	if len(h.Project) != 32 || len(h.Generation) != 32 || strings.Trim(h.Project+h.Generation, "0123456789abcdef") != "" || h.End < 0 {
		return "", core.ErrInvalid
	}
	return filepath.Join("projects", h.Project, h.Generation+".jsonl"), nil
}

func (t sqlTx) newTranscript(s sessionRow) (transcriptHead, error) {
	h := transcriptHead{Project: digest([]byte(s.Scope))[:32], Generation: uid()}
	path, err := h.path()
	if err != nil {
		return h, err
	}
	root := t.tx.Root
	if err = root.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return h, err
	}
	f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return h, err
	}
	t.tx.AfterRollback = append(t.tx.AfterRollback, func() { _ = root.Remove(path) })
	line := transcriptLine{Type: "session", Session: s.ID, Scope: s.Scope, Timestamp: now(), UUID: uid()}
	if s.ParentID != "" {
		line.Fork = &s.ForkAt
	}
	data := append(raw(line), '\n')
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return h, err
	}
	h.End = int64(len(data))
	h.Last = line.UUID
	return h, put(t, "transcripts", s.ID, h)
}

func (t sqlTx) ensureTranscript(s sessionRow) (transcriptHead, error) {
	h, err := get[transcriptHead](t, "transcripts", s.ID)
	if errors.Is(err, core.ErrNotFound) {
		return t.newTranscript(s)
	}
	return h, err
}

func (h transcriptHead) open(root *os.Root, write bool) (*os.File, error) {
	path, err := h.path()
	if err != nil {
		return nil, err
	}
	flag := os.O_RDONLY
	if write {
		flag = os.O_RDWR
	}
	f, err := root.OpenFile(path, flag, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && (!st.Mode().IsRegular() || st.Size() < h.End) {
		err = fmt.Errorf("%w: truncated transcript", core.ErrConflict)
	}
	if err == nil && write && st.Size() > h.End {
		// A cancelled or crashed transaction may have left an unpublished tail.
		err = f.Truncate(h.End)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (t sqlTx) appendLines(sid string, msgs []core.Message) ([]lineRef, error) {
	h, err := get[transcriptHead](t, "transcripts", sid)
	if errors.Is(err, core.ErrNotFound) {
		// Low-level Store clients can insert messages without a session.
		// Never replace a lost head when published locators already exist.
		exists, queryErr := t.tx.Client.Message.Query().Where(message.SessionIDEQ(sid)).Exist(t.tx.Ctx)
		if queryErr != nil {
			return nil, queryErr
		}
		if exists {
			return nil, core.ErrConflict
		}
		h, err = t.newTranscript(sessionRow{SessionInfo: SessionInfo{ID: sid}})
	}
	if err != nil {
		return nil, err
	}
	f, err := h.open(t.tx.Root, true)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	refs := make([]lineRef, len(msgs))
	for i, m := range msgs {
		if err := t.tx.Ctx.Err(); err != nil {
			return nil, err
		}
		kind := "message"
		if m.ForkPoint.MessageVersion > 1 {
			kind = "revision"
		}
		line := transcriptLine{Type: kind, Session: sid, UUID: uid(), Parent: h.Last, Timestamp: now(), Message: &m}
		data, err := json.Marshal(line)
		if err != nil {
			return nil, err
		}
		data = append(data, '\n')
		if _, err = f.WriteAt(data, h.End); err != nil {
			return nil, err
		}
		refs[i] = lineRef{Offset: h.End, Length: int64(len(data)), Hash: digest(raw(m))}
		h.End += int64(len(data))
		h.Last = line.UUID
	}
	if err = f.Sync(); err != nil {
		return nil, err
	}
	return refs, put(t, "transcripts", sid, h)
}

func (ref lineRef) bytes(f io.ReaderAt, h transcriptHead) ([]byte, error) {
	if ref.Offset < 0 || ref.Length < 2 || ref.Length > h.End-ref.Offset {
		return nil, core.ErrConflict
	}
	data, err := io.ReadAll(io.NewSectionReader(f, ref.Offset, ref.Length))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != ref.Length || data[len(data)-1] != '\n' {
		return nil, core.ErrConflict
	}
	return data, nil
}

func (ref lineRef) read(f io.ReaderAt, h transcriptHead, sid string) (core.Message, error) {
	data, err := ref.bytes(f, h)
	if err != nil {
		return core.Message{}, err
	}
	var line transcriptLine
	if json.Unmarshal(data, &line) != nil {
		return core.Message{}, fmt.Errorf("%w: malformed transcript record", core.ErrConflict)
	}
	if line.Session != sid || line.Message == nil || digest(raw(*line.Message)) != ref.Hash {
		return core.Message{}, fmt.Errorf("%w: invalid transcript record", core.ErrConflict)
	}
	return *line.Message, nil
}

// DisplayHistory returns the visible inputs and answers, including accepted
// inputs from failed runs. These are not new fork points.
func (s *Session) DisplayHistory(ctx context.Context) ([]core.Message, bool, error) {
	messages, _, only, err := s.DisplayConversation(ctx)
	return messages, only, err
}

// DisplayConversation also supplies failed outcomes keyed by run ID. Hosts
// must translate error diagnostics before displaying them. Never infer a
// final answer, execution permission or a replay from these records.
func (s *Session) DisplayConversation(ctx context.Context) ([]core.Message, map[string]RunResult, bool, error) {
	messages, only, err := s.committedHistory(ctx)
	if err != nil || only {
		return messages, nil, only, err
	}
	failed, err := s.e.failedTurns(ctx, s.ID)
	if err != nil {
		return nil, nil, false, err
	}
	outcomes := make(map[string]RunResult, len(failed))
	for _, f := range failed {
		outcomes[f.input.RunID] = RunResult{RunID: f.input.RunID, State: "Failed", Reason: f.reason}
	}
	return interleaveFailedTurns(messages, failed, nil), outcomes, false, nil
}

// If a stored message no longer fits the runtime type, retry with the stable
// text fields only. Model, fork and replay paths never use this projection.
func (s *Session) committedHistory(ctx context.Context) (messages []core.Message, historyOnly bool, err error) {
	s.mu.Lock()
	version, scope, only := s.Version, s.Scope, s.HistoryOnly
	s.mu.Unlock()
	for p := (Page{Limit: 200}); ; {
		page, err := s.Messages(ctx, p)
		if err != nil {
			if ctx.Err() != nil || !errors.Is(err, core.ErrConflict) && !isFormatError(err) {
				return nil, false, err
			}
			break
		}
		messages = append(messages, page.Items...)
		if page.Next == "" {
			return messages, only, nil
		}
		p.After = page.Next
	}
	messages = nil
	err = s.e.store.View(ctx, func(r Reader) error {
		db, ok := r.(sqlReader)
		if !ok || db.tx.Root == nil {
			return core.ErrConflict
		}
		row, err := sessionView(r, s.ID)
		if err != nil || !row.InternalHistory || row.Version != version || row.Scope != scope {
			return core.ErrConflict
		}
		messages, err = db.displayText(s.ID)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	s.e.displayOnly.Store(s.ID, version)
	return messages, true, nil
}

// Verify the original message bytes against their index before projecting
// text. In particular, never reconstruct or execute a tool from an old part.
func (r sqlReader) displayText(sid string) ([]core.Message, error) {
	h, err := get[transcriptHead](r, "transcripts", sid)
	if err != nil {
		return nil, err
	}
	f, err := h.open(r.tx.Root, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := r.tx.Client.Message.Query().Where(message.SessionIDEQ(sid)).Order(message.BySeq(), message.ByID()).All(r.tx.Ctx)
	if err != nil {
		return nil, err
	}
	var out []core.Message
	for _, row := range rows {
		if err := r.tx.Ctx.Err(); err != nil {
			return nil, err
		}
		var ref lineRef
		if json.Unmarshal(row.Body, &ref) != nil {
			return nil, core.ErrConflict
		}
		data, err := ref.bytes(f, h)
		if err != nil {
			return nil, err
		}
		var line struct {
			Session string `json:"sessionId"`
			Message json.RawMessage
		}
		if json.Unmarshal(data, &line) != nil || line.Session != sid || digest(line.Message) != ref.Hash {
			return nil, core.ErrConflict
		}
		var m struct {
			ID, RunID, Role string
			Text            *string
			Seq             int64
		}
		if json.Unmarshal(line.Message, &m) != nil || m.Role != row.Role || m.Seq != row.Seq {
			return nil, core.ErrConflict
		}
		text := core.Message{ID: m.ID, RunID: m.RunID, Role: m.Role, Seq: m.Seq}
		if messageKey(sid, text) != row.ID {
			return nil, core.ErrConflict
		}
		if m.Role == "user" || m.Role == "assistant" {
			if m.Text == nil {
				return nil, core.ErrConflict
			}
			text.Text = *m.Text
			out = append(out, text)
		}
	}
	if len(out) == 0 {
		return nil, core.ErrConflict
	}
	return out, nil
}

func (r sqlReader) readLines(sid string, refs []lineRef) ([]core.Message, error) {
	h, err := get[transcriptHead](r, "transcripts", sid)
	if err != nil {
		return nil, fmt.Errorf("transcript index: %v", err)
	}
	f, err := h.open(r.tx.Root, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := make([]core.Message, len(refs))
	for i, ref := range refs {
		if err := r.tx.Ctx.Err(); err != nil {
			return nil, err
		}
		out[i], err = ref.read(f, h, sid)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r sqlReader) indexedMessages(sid string, rows []*ent.Message) ([]core.Message, error) {
	refs := make([]lineRef, len(rows))
	for i, row := range rows {
		if err := decode(row.Body, &refs[i]); err != nil {
			return nil, err
		}
	}
	xs, err := r.readLines(sid, refs)
	if err != nil {
		return nil, err
	}
	for i, row := range rows {
		if xs[i].Role != row.Role || messageKey(sid, xs[i]) != row.ID {
			return nil, core.ErrConflict
		}
		xs[i].Seq = row.Seq
		xs[i].ForkPoint.MessageVersion = row.Revision
	}
	return xs, nil
}

// Normal completion appends just this turn, never re-encodes prior history.
func (t sqlTx) appendTurn(sid string, msgs []core.Message) ([]lineRef, error) {
	refs, err := t.appendLines(sid, msgs)
	if err != nil {
		return nil, err
	}
	for i, m := range msgs {
		if err := t.tx.Client.Message.Create().SetID(messageKey(sid, m)).SetSessionID(sid).SetSeq(m.Seq).SetRole(m.Role).SetRevision(m.ForkPoint.MessageVersion).SetBody([]byte(raw(refs[i]))).Exec(t.tx.Ctx); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

// Fork and edit may replace the logical list. Reuse unchanged rows
// and append only changed versions, leaving older receipts addressable.
func (t sqlTx) indexMessages(sid string, msgs []core.Message, existing []*ent.Message) error {
	pending := map[string]*ent.Message{}
	var lastSeq int64
	for _, row := range existing {
		lastSeq = max(lastSeq, row.Seq)
		pending[row.ID] = row
	}
	var changed []core.Message
	var keys []string
	for i, m := range msgs {
		if m.Seq <= 0 {
			m.Seq = int64(i) + 1
		}
		m.ForkPoint.MessageVersion = max(1, m.ForkPoint.MessageVersion)
		id := messageKey(sid, m)
		if row := pending[id]; row != nil {
			var prev lineRef
			if err := decode(row.Body, &prev); err != nil {
				return err
			}
			if prev.Hash == digest(raw(m)) && row.Seq == m.Seq && row.Role == m.Role && row.Revision == m.ForkPoint.MessageVersion {
				delete(pending, id)
				continue
			}
		}
		keys = append(keys, id)
		changed = append(changed, m)
	}
	if len(existing) > 0 && (len(pending) > 0 || slices.ContainsFunc(changed, func(m core.Message) bool { return m.Seq <= lastSeq })) {
		head, err := get[transcriptHead](t, "transcripts", sid)
		if err != nil {
			return err
		}
		head.Rewrite++
		if err := put(t, "transcripts", sid, head); err != nil {
			return err
		}
	}
	if len(changed) > 0 {
		refs, err := t.appendLines(sid, changed)
		if err != nil {
			return err
		}
		for i, m := range changed {
			id := keys[i]
			c := t.tx.Client.Message
			if pending[id] == nil {
				err = c.Create().SetID(id).SetSessionID(sid).SetSeq(m.Seq).SetRole(m.Role).SetRevision(m.ForkPoint.MessageVersion).SetBody([]byte(raw(refs[i]))).Exec(t.tx.Ctx)
			} else {
				err = c.UpdateOneID(id).SetSeq(m.Seq).SetRole(m.Role).SetRevision(m.ForkPoint.MessageVersion).SetBody([]byte(raw(refs[i]))).AddVersion(1).Exec(t.tx.Ctx)
			}
			if err != nil {
				return err
			}
			delete(pending, id)
		}
	}
	for id := range pending {
		if err := t.tx.Client.Message.DeleteOneID(id).Exec(t.tx.Ctx); err != nil {
			return err
		}
	}
	return nil
}

func (t sqlTx) retireTranscript(sid string) error {
	h, err := get[transcriptHead](t, "transcripts", sid)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	path, err := h.path()
	if err != nil {
		return err
	}
	if err = t.tx.RecordDelete("transcripts", sid); err != nil {
		return err
	}
	if err = put(t, "retired_transcripts", h.Generation, h); err != nil {
		return err
	}
	t.tx.AfterCommit = append(t.tx.AfterCommit, func() { _ = store.Collect(t.tx.Root, path) })
	return nil
}

// Existing SQLite transcripts are converted once under the writer lock.
// An interrupted conversion leaves the old rows and their bodies intact.
func (s *recordStore) initializeTranscripts(ctx context.Context) error {
	return s.Update(ctx, func(tx Transaction) error {
		t := tx.(sqlTx)
		retired, err := rows[transcriptHead](t, "retired_transcripts")
		if err != nil {
			return err
		}
		for _, h := range retired {
			path, err := h.path()
			if err != nil {
				return err
			}
			err = store.Collect(t.tx.Root, path)
			if errors.Is(err, store.ErrBusy) {
				continue
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err = tx.Delete("retired_transcripts", h.Generation); err != nil {
				return err
			}
		}
		if _, err := tx.Get("storage_format", "jsonl"); err == nil {
			return nil
		} else if !errors.Is(err, core.ErrNotFound) {
			return err
		}
		sessions, err := rows[sessionRow](tx, "sessions")
		if err != nil {
			return err
		}
		for _, session := range sessions {
			if !session.InternalHistory {
				continue
			}
			if _, err = t.ensureTranscript(session); err != nil {
				return err
			}
			if err = t.importHistory(session.ID); err != nil {
				return err
			}
		}
		runs, err := rows[runRow](tx, "runs")
		if err != nil {
			return err
		}
		for _, r := range runs {
			if !terminal(r.State) || r.Result.Message == nil || len(r.Transcript) != 0 {
				continue
			}
			if _, err := get[transcriptHead](t, "transcripts", r.SessionID); errors.Is(err, core.ErrNotFound) {
				continue
			} else if err != nil {
				return err
			}
			for _, m := range []core.Message{r.Input, *r.Result.Message} {
				row, err := t.tx.Client.Message.Get(ctx, messageKey(r.SessionID, m))
				if err != nil {
					return err
				}
				var ref lineRef
				if m.Role == "user" && row.Revision > 1 {
					ref, err = get[lineRef](tx, "revisions:"+r.SessionID, versionKey(m.ID, 1))
				} else {
					err = decode(row.Body, &ref)
				}
				if err != nil {
					return err
				}
				r.Transcript = append(r.Transcript, ref)
			}
			if err = t.hydrate(&r); err != nil {
				return err
			}
			if err = put(tx, "runs", r.ID, r); err != nil {
				return err
			}
			task, err := get[taskRow](tx, "tasks", r.TaskID)
			if err != nil {
				return err
			}
			task.Goal = ""
			if err = t.tx.RecordPut("tasks", task.ID, raw(task)); err != nil {
				return err
			}
		}
		return put(tx, "storage_format", "jsonl", 1)
	})
}

func (t sqlTx) importHistory(sid string) error {
	items, err := t.tx.Client.Message.Query().Where(message.SessionIDEQ(sid)).Order(message.BySeq(), message.ByID()).All(t.tx.Ctx)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	bucket := "revisions:" + sid
	versions, err := t.List(bucket)
	if err != nil {
		return err
	}
	// Preserve the original before each edit. Old SQL data has no global
	// edit clock, so group by sequence and order each group by revision.
	type entry struct {
		msg                core.Message
		rowID, revisionKey string
	}
	entries := make([]entry, 0, len(items)+len(versions))
	for _, item := range items {
		var m core.Message
		if err = decode(item.Body, &m); err != nil {
			return err
		}
		if m.Role == "" || messageKey(sid, m) != item.ID {
			return core.ErrInvalid
		}
		m.Seq, m.Role, m.ForkPoint.MessageVersion = item.Seq, item.Role, item.Revision
		entries = append(entries, entry{msg: m, rowID: item.ID})
	}
	for k, data := range versions {
		var m core.Message
		if err = decode(data, &m); err != nil {
			return err
		}
		if m.Role == "" || k != versionKey(m.ID, m.ForkPoint.MessageVersion) {
			return core.ErrInvalid
		}
		entries = append(entries, entry{msg: m, revisionKey: k})
	}
	slices.SortStableFunc(entries, func(a, b entry) int {
		if c := cmp.Compare(a.msg.Seq, b.msg.Seq); c != 0 {
			return c
		}
		return cmp.Compare(a.msg.ForkPoint.MessageVersion, b.msg.ForkPoint.MessageVersion)
	})
	msgs := make([]core.Message, len(entries))
	for i, entry := range entries {
		msgs[i] = entry.msg
	}
	refs, err := t.appendLines(sid, msgs)
	if err != nil {
		return err
	}
	for i, entry := range entries {
		if entry.revisionKey != "" {
			err = t.tx.RecordPut(bucket, entry.revisionKey, raw(refs[i]))
		} else {
			err = t.tx.Client.Message.UpdateOneID(entry.rowID).SetBody([]byte(raw(refs[i]))).AddVersion(1).Exec(t.tx.Ctx)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r sqlReader) hydrate(run *runRow) error {
	if len(run.Transcript) != 2 {
		return core.ErrConflict
	}
	msgs, err := r.readLines(run.SessionID, run.Transcript)
	if err != nil {
		return err
	}
	if msgs[0].RunID != run.ID || msgs[1].RunID != run.ID || msgs[0].ID != run.Input.ID {
		return core.ErrConflict
	}
	run.Input.Text, run.Input.Parts = msgs[0].Text, msgs[0].Parts
	run.Result.Text, run.Result.Message = msgs[1].Text, &msgs[1]
	return nil
}

func (r sqlReader) messagePage(sid string, p Page) (PageOf[core.Message], error) {
	var page PageOf[core.Message]
	offset, limit, err := pageBounds(p)
	if err != nil {
		return page, err
	}
	q := r.tx.Client.Message.Query().Where(message.SessionIDEQ(sid))
	rows, err := q.Clone().Order(message.BySeq(), message.ByID()).Offset(offset).Limit(limit + 1).All(r.tx.Ctx)
	if err != nil {
		return page, err
	}
	if len(rows) == 0 {
		if offset > 0 {
			n, err := q.Count(r.tx.Ctx)
			if err != nil {
				return page, err
			}
			if offset > n {
				return page, core.ErrInvalid
			}
		}
		return page, nil
	}
	if len(rows) > limit {
		rows = rows[:limit]
		page.Next = strconv.Itoa(offset + limit)
	}
	page.Items, err = r.indexedMessages(sid, rows)
	return page, err
}
