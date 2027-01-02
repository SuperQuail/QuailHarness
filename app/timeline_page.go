package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"entgo.io/ent/dialect/sql"
	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/app/internal/store/ent/message"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
	"github.com/superquail/quailharness/core"
)

// TimelinePage 按时间正序展示一页。Positions 使用页内下标，Failures 只在
// 运行最后一条所在页返回。HasLaterReply 表示更晚页已有主任务有效回复。
type TimelinePage struct {
	Snapshot      *RunSnapshot // Only present on the verified latest page.
	Messages      []core.Message
	Positions     map[int]TimelinePosition
	Failures      map[string]RunResult
	HistoryOnly   bool
	Previous      string
	HasLaterReply bool
}

// LatestRunForSession 沿用 LatestRuns 的占用、活跃、开始时间和 ID 优先级。
// 已存在但从未运行的会话返回零值。
func (e *Engine) LatestRunForSession(ctx context.Context, sessionID string) (Run, error) {
	if !validIndexID(sessionID) {
		return Run{}, core.ErrInvalid
	}
	var latest Run
	err := e.store.View(ctx, func(r Reader) error {
		row, err := sessionView(r, sessionID)
		if err != nil {
			return err
		}
		latest, err = latestSessionRun(r, sessionID, row.Busy)
		return err
	})
	if err != nil {
		return Run{}, err
	}
	return latest, nil
}

// runHeader never hydrates input or result text from a JSONL transcript.
func runHeader(r Reader, id string) (Run, error) {
	db, ok := r.(sqlReader)
	if !ok {
		return get[Run](r, "runs", id)
	}
	row, err := db.tx.Client.Run.Query().Where(run.IDEQ(id)).Select(run.FieldID, run.FieldSessionID, run.FieldState, run.FieldControlVersion, run.FieldRuntimeState).Only(db.tx.Ctx)
	if ent.IsNotFound(err) {
		return Run{}, core.ErrNotFound
	}
	if err != nil {
		return Run{}, err
	}
	var header Run
	if err := decodeState(row.RuntimeState, &header); err != nil {
		return Run{}, err
	}
	header.ID, header.SessionID, header.State, header.Version = row.ID, row.SessionID, row.State, row.ControlVersion
	return header, nil
}

// Keep the same priority for the monitor and timeline. Resolve the winning
// ID first so SQL never hydrates transcripts or orders by large payloads.
func latestSessionRun(r Reader, sessionID, busy string) (Run, error) {
	var latest Run
	if db, ok := r.(sqlReader); ok {
		ctx := db.tx.Ctx
		q := db.tx.Client.Run.Query().Where(run.SessionIDEQ(sessionID))
		active := q.Clone().Where(run.StateNotIn("", "Succeeded", "Partial", "Failed", "Cancelled", "Unknown"))
		candidates := []*ent.RunQuery{active, q.Clone()}
		if busy != "" {
			candidates = append([]*ent.RunQuery{active.Clone().Where(run.IDEQ(busy))}, candidates...)
		}
		for _, candidate := range candidates {
			id, err := candidate.Order(run.ByStartedAt(sql.OrderDesc()), run.ByID(sql.OrderDesc())).FirstID(ctx)
			if ent.IsNotFound(err) {
				continue
			}
			if err != nil {
				return Run{}, err
			}
			return runHeader(r, id)
		}
		return Run{}, nil
	}
	var best runKey
	err := visitRunIndex(r, func(v runRow, bad bool) {
		if v.SessionID != sessionID {
			return
		}
		if k := runKeyOf(v, busy); latest.ID == "" || k.after(best) {
			if bad {
				v.WaitReason, v.ApprovalID = "", ""
			}
			latest, best = v.Run, k
		}
	})
	return latest, err
}

// Seek to the last committed row still owed, plus the number of display-only
// inputs following it. These inputs can span several pages without their own
// transcript sequence. No message content, request key or file path is sent.
type timelineCursor struct {
	Seq      int64  `json:"s,omitempty"`
	ID       string `json:"i,omitempty"`
	Revision int64  `json:"r,omitempty"`
	Extra    int    `json:"n,omitempty"`
	Later    bool   `json:"l,omitempty"`
	Full     bool   `json:"f,omitempty"`
	Check    string `json:"c"`
}

func (c timelineCursor) token(sid string, head transcriptHead, edge []core.Message) string {
	c.Check = ""
	if !c.Full && len(edge) != 0 {
		// A previously busy input can acquire its committed sequence and
		// fork point while a page of its appends is already on screen.
		edge = slices.Clone(edge)
		for i := range edge {
			edge[i].Seq, edge[i].ForkPoint = 0, core.ForkPoint{}
		}
	}
	c.Check = digest(raw([]any{sid, head.Generation, head.Rewrite, c, edge}))
	return "t1." + base64.RawURLEncoding.EncodeToString(raw(c))
}

func parseTimelineCursor(before string) (timelineCursor, error) {
	var c timelineCursor
	if before == "" {
		return c, nil
	}
	v, ok := strings.CutPrefix(before, "t1.")
	if !ok || len(v) > 1024 {
		return c, core.ErrConflict
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(v)
	if err != nil || json.Unmarshal(b, &c) != nil || len(c.Check) != 64 || c.Extra < 0 || c.Seq < 0 || (c.Seq == 0) != (c.ID == "") || len(c.ID) > 191 {
		return timelineCursor{}, core.ErrConflict
	}
	return c, nil
}

// DisplayTimelinePage 首次传空 before，之后传上页的 Previous。默认 100 条，
// 最多 200 条。游标失效返回 core.ErrConflict，应重新加载最新页。
func (s *Session) DisplayTimelinePage(ctx context.Context, before string, limit int) (TimelinePage, error) {
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 200 {
		return TimelinePage{}, core.ErrInvalid
	}
	cursor, err := parseTimelineCursor(before)
	if err != nil {
		return TimelinePage{}, err
	}
	s.mu.Lock()
	sid, scope, only := s.ID, s.Scope, s.HistoryOnly
	s.mu.Unlock()
	var page TimelinePage
	var external bool
	err = s.e.store.View(ctx, func(r Reader) error {
		row, err := sessionView(r, sid)
		if err != nil {
			if before != "" && errors.Is(err, core.ErrNotFound) {
				return core.ErrConflict
			}
			return err
		}
		if row.Scope != scope {
			return core.ErrConflict
		}
		page.HistoryOnly = only || s.e.sessionInfo(row).HistoryOnly
		bind := func() error {
			if before != "" || page.HistoryOnly {
				return nil
			}
			snap, err := s.e.runSnapshot(r, row)
			if errors.Is(err, core.ErrDenied) {
				return err
			}
			if err != nil {
				// Leave Snapshot nil. A bad run header must not change the
				// transcript's history mode or authorize live controls.
				return ctx.Err()
			}
			page.Snapshot = &snap
			return nil
		}
		if !row.InternalHistory {
			external = true
			return bind()
		}
		db, ok := r.(sqlReader)
		if !ok || db.tx.Root == nil {
			// The in-memory Store and injected SQL adapters store a whole
			// transcript. Reuse this transaction for their existing projection.
			if before != "" && !cursor.Full {
				return core.ErrConflict
			}
			cursor.Full = true
			view := timelineSnapshot{runs: make(map[string]timelineRun)}
			pending, err := readTurns(ctx, r, sid, &view, false, nil)
			if err != nil {
				return err
			}
			page.Messages, page.Positions, page.Failures = renderTimeline(view.messages, pending, view.runs)
			if err := page.trim(sid, transcriptHead{}, before, cursor, limit); err != nil {
				return err
			}
			return bind()
		}
		head, err := get[transcriptHead](db, "transcripts", sid)
		if errors.Is(err, core.ErrNotFound) {
			// StartBotSession admits the first turn at version 2. Its head
			// is created on first commit, never by a display request.
			if row.Seq != 0 || row.HistoryOnly || cursor.Seq != 0 || cursor.Full {
				return core.ErrConflict
			}
			exists, err := db.tx.Client.Message.Query().Where(message.SessionIDEQ(sid)).Exist(ctx)
			if err != nil {
				return err
			}
			if exists {
				return core.ErrConflict
			}
			if err := db.timelineOverlays(row, nil, true, &page); err != nil {
				return err
			}
			if err := page.trim(sid, head, before, cursor, limit); err != nil {
				return err
			}
			return bind()
		}
		if err != nil {
			return err
		}
		f, err := head.open(db.tx.Root, false)
		if err != nil {
			return err
		}
		defer f.Close()
		if !cursor.Full {
			if err := db.timelineWindow(row, head, f, cursor, limit, &page); err != nil {
				if !errors.Is(err, errTimelineFormat) {
					return err
				}
				if before != "" {
					return core.ErrConflict
				}
				cursor.Full = true
			}
		}
		if cursor.Full {
			// Only the existing, whole-transcript verifier can project old
			// formats. Never combine a partial text decode with run overlays.
			ms, err := db.displayText(sid)
			if err != nil {
				return err
			}
			page = TimelinePage{Messages: ms, HistoryOnly: true}
		}
		if err := page.trim(sid, head, before, cursor, limit); err != nil {
			return err
		}
		if cursor.Full && before == "" {
			s.e.displayOnly.Store(sid, row.Version)
		}
		return bind()
	})
	if err != nil {
		return TimelinePage{}, err
	}
	if external {
		// Non-local adapters expose only a complete snapshot. Never invoke
		// an external history provider from inside a Store transaction.
		if before != "" && !cursor.Full {
			return TimelinePage{}, core.ErrConflict
		}
		cursor.Full = true
		var displayOnly bool
		page.Messages, page.Positions, page.Failures, displayOnly, err = s.DisplayTimeline(ctx)
		if err != nil {
			return TimelinePage{}, err
		}
		page.HistoryOnly = page.HistoryOnly || displayOnly
		if page.HistoryOnly {
			page.Snapshot = nil
		}
		if err = page.trim(sid, transcriptHead{}, before, cursor, limit); err != nil {
			return TimelinePage{}, err
		}
	}
	return page, nil
}

var errTimelineFormat = errors.New("timeline message format")

func (db sqlReader) timelineWindow(row sessionRow, head transcriptHead, f io.ReaderAt, cursor timelineCursor, limit int, page *TimelinePage) error {
	ctx := db.tx.Ctx
	q := db.tx.Client.Message.Query().Where(message.SessionIDEQ(row.ID))
	older := q.Clone()
	if cursor.Check != "" {
		older.Where(message.SeqLTE(cursor.Seq), message.Or(message.SeqLT(cursor.Seq), message.IDLTE(cursor.ID)))
	}
	rows, err := older.Order(message.BySeq(sql.OrderDesc()), message.ByID(sql.OrderDesc())).Limit(limit + 1).All(ctx)
	if err != nil {
		return err
	}
	if cursor.Seq != 0 && (len(rows) == 0 || rows[0].Seq != cursor.Seq || rows[0].ID != cursor.ID || rows[0].Revision != cursor.Revision) {
		return core.ErrConflict
	}
	slices.Reverse(rows)
	tail := cursor.Check == ""
	if cursor.Extra > 0 {
		// A failure between two turns belongs immediately before the next
		// committed user. This also covers a tail that has since committed.
		next, err := q.Where(message.SeqGTE(cursor.Seq), message.Or(message.SeqGT(cursor.Seq), message.IDGT(cursor.ID))).
			Order(message.BySeq(), message.ByID()).Limit(1).All(ctx)
		if err != nil {
			return err
		}
		tail = len(next) == 0
		rows = append(rows, next...)
	}
	var messages []core.Message
	for _, index := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		var ref lineRef
		if decode(index.Body, &ref) != nil {
			return core.ErrConflict
		}
		m, err := ref.read(f, head, row.ID)
		if err != nil {
			if errors.Is(err, core.ErrConflict) || isFormatError(err) {
				return errTimelineFormat
			}
			return err
		}
		if !matchesTimelineIndex(row.ID, m, index) {
			return core.ErrConflict
		}
		messages = append(messages, m)
	}
	return db.timelineOverlays(row, messages, tail, page)
}

func (db sqlReader) timelineOverlays(row sessionRow, messages []core.Message, tail bool, page *TimelinePage) error {
	snapshot := timelineSnapshot{messages: messages, runs: make(map[string]timelineRun)}
	ids, err := db.timelineRunIDs(row, messages, tail)
	if err != nil {
		return err
	}
	pending, err := readTurns(db.tx.Ctx, db, row.ID, &snapshot, false, &turnWindow{busy: row.Busy, ids: ids})
	if err != nil {
		return err
	}
	page.Messages, page.Positions, page.Failures = renderTimeline(snapshot.messages, pending, snapshot.runs)
	return nil
}

func matchesTimelineIndex(sid string, m core.Message, index *ent.Message) bool {
	return m.Seq > 0 && m.Seq == index.Seq && m.Role == index.Role && messageKey(sid, m) == index.ID && m.ForkPoint.MessageVersion == index.Revision
}

// trim works on a bounded window of committed rows expanded with display-only
// inputs. An extra row detects more history without a transcript COUNT/OFFSET.
func (p *TimelinePage) trim(sid string, head transcriptHead, before string, c timelineCursor, limit int) error {
	ms, pos, failures := p.Messages, p.Positions, p.Failures
	end := len(ms)
	if before != "" {
		base := 0
		if c.Seq > 0 {
			idx := slices.IndexFunc(ms, func(m core.Message) bool {
				return m.Seq == c.Seq && messageKey(sid, m) == c.ID && m.ForkPoint.MessageVersion == c.Revision
			})
			if idx < 0 {
				return core.ErrConflict
			}
			base = idx + 1
		}
		if c.Extra > len(ms)-base {
			return core.ErrConflict
		}
		end = base + c.Extra
		if end == 0 || c.token(sid, head, ms[base:end]) != before {
			return core.ErrConflict
		}
		// A busy turn in the overlap may have accepted a response since
		// the newer page was loaded. A mere request receipt is insufficient.
		for i, position := range pos {
			if i >= end && position.ModelResponded {
				c.Later = true
				break
			}
		}
	}
	start := max(0, end-limit)
	p.HasLaterReply = c.Later
	p.Messages = slices.Clone(ms[start:end])
	p.Positions = make(map[int]TimelinePosition)
	p.Failures = make(map[string]RunResult)
	for i := start; i < end; i++ {
		if position, ok := pos[i]; ok {
			p.Positions[i-start] = position
			c.Later = c.Later || position.ModelResponded
		}
		id := ms[i].RunID
		if result, ok := failures[id]; ok && (i+1 == len(ms) || ms[i+1].RunID != id) {
			p.Failures[id] = result
		}
	}
	if start > 0 {
		next := timelineCursor{Full: c.Full, Later: c.Later}
		base := start
		for base > 0 && (c.Full || ms[base-1].Seq == 0) {
			base--
		}
		if base != 0 {
			m := ms[base-1]
			next.Seq, next.ID, next.Revision = m.Seq, messageKey(sid, m), m.ForkPoint.MessageVersion
		}
		next.Extra = start - base
		p.Previous = next.token(sid, head, ms[base:start])
	}
	return nil
}

// Window inputs and activity use the same membership check. With a plain
// session_id predicate SQLite prefers a session-wide index walk over a short
// primary-key IN list. Unary + disqualifies only that index term, leaving the
// session ownership check in SQL. Both operands are strings for this column.
func (db sqlReader) sessionRunsByID(sid string, ids []string) *ent.RunQuery {
	q := db.tx.Client.Run.Query().Where(run.IDIn(ids...))
	if db.tx.Root == nil {
		return q.Where(run.SessionIDEQ(sid))
	}
	return q.Where(func(s *sql.Selector) {
		s.Where(sql.ExprP("+"+s.C(run.FieldSessionID)+" = ?", sid))
	})
}

// Do not hydrate successful runs or read another session's runtime records.
// With no failed or cancelled turns the only overlays are the visible inputs
// and the current occupant. Interleaving older pending turns needs their next
// successful anchor, even when a manual compaction intervenes.
func (db sqlReader) timelineRunIDs(row sessionRow, ms []core.Message, tail bool) ([]string, error) {
	ctx := db.tx.Ctx
	visible := make(map[string]bool)
	ids := make([]string, 0, len(ms)+1)
	for _, m := range ms {
		if m.Role == "user" && m.RunID != "" && !visible[m.RunID] {
			visible[m.RunID] = true
			ids = append(ids, m.RunID)
		}
	}
	if !tail && len(ids) == 0 {
		return nil, nil
	}
	q := db.tx.Client.Run.Query().Where(run.SessionIDEQ(row.ID))
	pending, err := q.Clone().Where(run.StateIn("Failed", "Unknown", "Cancelled")).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if !pending && row.Busy == "" {
		return ids, nil
	}
	// Walk just the ordered ID/state columns. A group of pending inputs is
	// needed iff its next committed user is visible, or we include the tail.
	// Most recent windows need only a few headers. Stop once we have found
	// all visible user IDs and their preceding boundary. The ordered stream
	// stays in the same transaction for old pages, forks and sparse histories.
	include, unseen := tail, len(visible)
	const batch = 256
	for offset := 0; ; offset += batch {
		var headers []struct{ ID, State string }
		if err := q.Clone().Order(run.ByStartedAt(sql.OrderDesc()), run.ByID(sql.OrderDesc())).Offset(offset).Limit(batch).
			Select(run.FieldID, run.FieldState).Scan(ctx, &headers); err != nil {
			return nil, err
		}
		for _, h := range headers {
			if visible[h.ID] {
				unseen--
			}
			switch h.State {
			case "Succeeded", "Partial":
				if visible[h.ID] {
					include = true
				} else if include {
					// Check just the preceding boundary. A manual compaction
					// has no input. An unreadable successful overlay is still an
					// anchor, exactly as in the full display decoder.
					boundary, err := q.Clone().Where(run.IDEQ(h.ID)).Select(run.FieldRuntimeState).Only(ctx)
					if err != nil {
						return nil, err
					}
					var data turnEntry
					include = decodeState(boundary.RuntimeState, &data) == nil && (data.Input.Role != "user" || data.Input.RunID != h.ID)
				}
			default:
				if include && (h.State == "Failed" || h.State == "Unknown" || h.State == "Cancelled" || h.ID == row.Busy) {
					ids = append(ids, h.ID)
				}
			}
			if unseen == 0 && !include {
				return ids, nil
			}
		}
		if len(headers) < batch {
			return ids, nil
		}
	}
}
