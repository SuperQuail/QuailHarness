package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
	"github.com/superquail/quailharness/app/internal/store/ent/session"
	"github.com/superquail/quailharness/core"
)

// ErrHistoryOnly prevents execution when only the transcript can be opened.
// It is distinct from a read-only workspace, which still permits model turns.
var ErrHistoryOnly = fmt.Errorf("%w: session history only", core.ErrUnsupported)

// Query identity columns independently of the runtime JSON decoder. A change
// to a frozen tool or role can make one row unreadable by this build. Never
// write a partially decoded row back or use it for execution.
type sessionHeader struct {
	ID, Scope, Title string
	ModelID          string    `sql:"model_id"`
	AccessMode       string    `sql:"access_mode"`
	Version          int64     `sql:"control_version"`
	UpdatedAt        time.Time `sql:"updated_at"`
	Runtime          []byte    `sql:"runtime_state"`
}

func (r sqlReader) sessionHeaders(q *ent.SessionQuery) ([]sessionHeader, error) {
	var rows []sessionHeader
	err := q.Select(session.FieldID, session.FieldScope, session.FieldTitle, session.FieldModelID,
		session.FieldControlVersion, session.FieldUpdatedAt, session.FieldRuntimeState, session.FieldAccessMode).Scan(r.tx.Ctx, &rows)
	return rows, err
}

func (h sessionHeader) view() sessionRow {
	// An absent history marker is different from an explicit external
	// history binding. Never infer an executable session from a new format.
	var state struct {
		sessionRow
		InternalHistory *bool
	}
	err := json.Unmarshal(h.Runtime, &state)
	row := state.sessionRow
	if err != nil || state.InternalHistory == nil || !core.ValidMode(core.AccessMode(h.AccessMode)) {
		row = sessionRow{SessionInfo: SessionInfo{HistoryOnly: true}, InternalHistory: true}
	} else {
		row.InternalHistory = *state.InternalHistory
	}
	row.ID, row.Scope, row.Title, row.ModelID = h.ID, h.Scope, h.Title, h.ModelID
	row.Version, row.UpdatedAt, row.AccessMode = h.Version, h.UpdatedAt.UTC(), core.AccessMode(h.AccessMode)
	return row
}

func isFormatError(err error) bool {
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	return errors.As(err, &syntax) || errors.As(err, &typ)
}

func sessionView(r Reader, id string) (sessionRow, error) {
	if tx, ok := r.(sqlTx); ok {
		r = tx.sqlReader
	}
	if db, ok := r.(sqlReader); ok {
		rows, err := db.sessionHeaders(db.tx.Client.Session.Query().Where(session.IDEQ(id)))
		if err != nil {
			return sessionRow{}, err
		}
		if len(rows) == 0 {
			return sessionRow{}, core.ErrNotFound
		}
		return rows[0].view(), nil
	}
	data, err := r.Get("sessions", id)
	if err != nil {
		return sessionRow{}, err
	}
	return sessionFromBytes(id, data), nil
}

func busySessions(r Reader) (map[string]string, error) {
	out := make(map[string]string)
	add := func(id string, raw []byte) {
		var header struct{ Busy string }
		if json.Unmarshal(raw, &header) == nil && header.Busy != "" {
			out[id] = header.Busy
		}
	}
	if db, ok := r.(sqlReader); ok {
		var rows []struct {
			ID      string
			Runtime []byte `sql:"runtime_state"`
		}
		if err := db.tx.Client.Session.Query().Select(session.FieldID, session.FieldRuntimeState).Scan(db.tx.Ctx, &rows); err != nil {
			return nil, err
		}
		for _, row := range rows {
			add(row.ID, row.Runtime)
		}
	} else {
		rows, err := r.List("sessions")
		if err != nil {
			return nil, err
		}
		for id, raw := range rows {
			add(id, raw)
		}
	}
	return out, nil
}

func sessionFromBytes(id string, data []byte) sessionRow {
	var row sessionRow
	if err := json.Unmarshal(data, &row); err != nil {
		var header struct {
			Scope, Title, ModelID string
			Version               int64
		}
		_ = json.Unmarshal(data, &header)
		row = sessionRow{SessionInfo: SessionInfo{ID: id, Title: header.Title, Scope: header.Scope, ModelID: header.ModelID, Version: header.Version, HistoryOnly: true}, InternalHistory: true}
	}
	return row
}

func (e *Engine) sessionInfo(row sessionRow) SessionInfo {
	row.ContextTokens = contextTokens(row.ModelID, row.ContextAnchor)
	row.HistoryOnly = e.historyOnly(row) || !e.sessionToolsAvailable(row)
	return row.SessionInfo
}

func (e *Engine) historyOnly(row sessionRow) bool {
	version, ok := e.displayOnly.Load(row.ID)
	return row.HistoryOnly || e.blockedSessions[row.ID] || ok && version == row.Version
}

// Execution paths always re-read authoritative state inside their transaction,
// including when the caller has a stale or manually constructed handle.
func (e *Engine) executableSession(r Reader, id string) (sessionRow, error) {
	if e.blockedSessions[id] {
		return sessionRow{}, ErrHistoryOnly
	}
	row, err := get[sessionRow](r, "sessions", id)
	if isFormatError(err) {
		return sessionRow{}, ErrHistoryOnly
	}
	if err != nil {
		return sessionRow{}, err
	}
	if e.historyOnly(row) || !row.InternalHistory && e.cfg.History == nil || !core.ValidMode(row.AccessMode) || !e.sessionToolsAvailable(row) {
		return sessionRow{}, ErrHistoryOnly
	}
	return row, nil
}

// Read only the stable run headers needed to order the sidebar and to keep
// incompatible runs out of recovery. Do not hydrate transcripts here.
func visitRunIndex(r Reader, visit func(runRow, bool)) error {
	var db sqlReader
	switch v := r.(type) {
	case sqlTx:
		db = v.sqlReader
	case sqlReader:
		db = v
	default:
		data, err := r.List("runs")
		if err != nil {
			return err
		}
		for id, raw := range data {
			var row runRow
			bad := json.Unmarshal(raw, &row) != nil
			row.ID = id
			visit(row, bad)
		}
		return nil
	}
	return visitSQLRunIndex(db, db.tx.Client.Run.Query(), visit)
}

func visitSQLRunIndex(db sqlReader, query *ent.RunQuery, visit func(runRow, bool)) error {
	var rows []struct {
		ID, State string
		SessionID string     `sql:"session_id"`
		Version   int64      `sql:"control_version"`
		Started   *time.Time `sql:"started_at"`
		Runtime   []byte     `sql:"runtime_state"`
	}
	err := query.Select(run.FieldID, run.FieldSessionID, run.FieldControlVersion, run.FieldState, run.FieldStartedAt, run.FieldRuntimeState).Scan(db.tx.Ctx, &rows)
	if err != nil {
		return err
	}
	for _, h := range rows {
		var row runRow
		bad := decodeState(h.Runtime, &row) != nil
		if bad {
			row = runRow{}
		}
		row.ID, row.SessionID, row.State, row.Version = h.ID, h.SessionID, h.State, h.Version
		if h.Started != nil {
			row.Started = h.Started.UTC()
		}
		visit(row, bad)
	}
	return nil
}

// Old execution data is not an instruction to run a tool again. Keep the
// session identity from the index even when the payload has changed shape.
func recoveryRecords[T any](tx Reader, bucket string, invalid func(id, runID, sid string)) ([]T, error) {
	data, err := tx.List(bucket)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(data))
	for _, id := range slices.Sorted(maps.Keys(data)) {
		var value T
		if err := json.Unmarshal(data[id], &value); err != nil {
			var header struct{ RunID, SessionID string }
			_ = json.Unmarshal(data[id], &header)
			invalid(id, header.RunID, header.SessionID)
			continue
		}
		out = append(out, value)
	}
	return out, nil
}

func (e *Engine) recoveryRows(tx Transaction, skip map[string]bool) ([]taskRow, []callRow, error) {
	sessions := map[string]string{}
	roots := map[string]string{}
	finished := map[string]bool{}
	if err := visitRunIndex(tx, func(row runRow, bad bool) {
		sessions[row.ID] = row.SessionID
		finished[row.ID] = terminal(row.State)
		if row.TaskID != "" {
			roots[row.TaskID] = row.ID
		}
		if bad && row.SessionID != "" {
			e.blockedSessions[row.SessionID] = true
		}
	}); err != nil {
		return nil, nil, err
	}
	block := func(runID, sid string) {
		if runID != "" {
			skip[runID] = true
		}
		if sid == "" {
			sid = sessions[runID]
		}
		if sid != "" {
			e.blockedSessions[sid] = true
		}
	}
	tasks, err := recoveryRecords[taskRow](tx, "tasks", func(id, runID, sid string) {
		if runID == "" {
			runID = roots[id]
		}
		block(runID, sid)
	})
	if err != nil {
		return nil, nil, err
	}
	calls, err := recoveryRecords[callRow](tx, "tool_calls", func(_, runID, sid string) { block(runID, sid) })
	if err != nil {
		return nil, nil, err
	}
	for _, t := range tasks {
		if t.SessionID == "" || skip[t.RunID] || t.Role == "" || terminal(t.State) {
			continue
		}
		// A stale worker row cannot make a completed parent runnable. Preserve
		// its receipts for reconciliation without launching a second worker.
		if finished[t.RunID] {
			skip[t.RunID] = true
			continue
		}
		row, err := sessionView(tx, t.SessionID)
		if err != nil {
			return nil, nil, err
		}
		if e.sessionInfo(row).HistoryOnly {
			block(t.RunID, t.SessionID)
			continue
		}
		// Check each running task against its own frozen tool set.
		for _, ref := range t.Tools {
			if _, ok := e.defs[ref]; !ok && !isMCP(ref) {
				block(t.RunID, t.SessionID)
				break
			}
		}
		if _, err = get[executionFrame](tx, "frames", t.ID); isFormatError(err) {
			block(t.RunID, t.SessionID)
		} else if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, nil, err
		}
	}
	for id, sid := range sessions {
		if e.blockedSessions[sid] {
			skip[id] = true
		}
	}
	return tasks, calls, nil
}
