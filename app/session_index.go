package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
	"github.com/superquail/quailharness/app/internal/store/ent/session"
	"github.com/superquail/quailharness/core"
)

// SessionSummary 仅供展示。Verified 表示已通过当前引擎解析能力和权限上限，
// 不代表授权。所有操作仍须经过工作区校验和引擎自己的执行检查。
type SessionSummary struct {
	SessionInfo
	Run      Run
	Verified bool
}

func validIndexID(id string) bool {
	return strings.TrimSpace(id) != "" && utf8.ValidString(id) && utf8.RuneCountInString(id) <= 191 && !strings.ContainsRune(id, 0)
}

// ReadSessionIndex 在同一 SQLite 快照中读取跨作用域的会话和运行摘要。
// sessionID 非空时精确查一条。未提供现有引擎时仅访问本机私有目录的索引。
func ReadSessionIndex(ctx context.Context, dir string, engine *Engine, sessionID string, p Page) (PageOf[SessionSummary], error) {
	var page PageOf[SessionSummary]
	_, limit, err := pageBounds(Page{Limit: p.Limit})
	if err != nil || sessionID != "" && (!validIndexID(sessionID) || p.After != "") {
		return page, core.ErrInvalid
	}
	var after string
	if p.After != "" {
		encoded, ok := strings.CutPrefix(p.After, "s1.")
		if !ok || len(encoded) > 1024 {
			return page, core.ErrInvalid
		}
		key, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
		if err != nil || !validIndexID(string(key)) || base64.RawURLEncoding.EncodeToString(key) != encoded {
			return page, core.ErrInvalid
		}
		after = string(key)
	}
	load := func(db sqlReader) error {
		query := db.tx.Client.Session.Query()
		if sessionID != "" {
			query.Where(session.IDEQ(sessionID))
		} else if after != "" {
			query.Where(session.IDGT(after))
		}
		// The immutable primary key is also the order of Sessions.List. A
		// deletion or rename ahead of the cursor cannot shift the next page.
		headers, err := db.sessionHeaders(query.Order(session.ByID()).Limit(limit + 1))
		if err != nil {
			return err
		}
		page.Next = ""
		if len(headers) > limit {
			headers = headers[:limit]
			page.Next = "s1." + base64.RawURLEncoding.EncodeToString([]byte(headers[limit-1].ID))
		}
		page.Items, err = db.sessionSummaries(engine, headers)
		return err
	}
	if engine == nil {
		_, err = store.ReadIndex(ctx, dir, func(tx *store.Tx) error { return load(sqlReader{tx}) })
		if errors.Is(err, store.ErrIndexAbsent) {
			err = nil
		}
	} else {
		if dir != engine.cfg.DataDir {
			return page, core.ErrConflict
		}
		err = engine.store.View(ctx, func(reader Reader) error {
			db, ok := reader.(sqlReader)
			if !ok || db.tx.Root == nil {
				return core.ErrUnsupported
			}
			return load(db)
		})
	}
	if err != nil {
		return PageOf[SessionSummary]{}, err
	}
	if sessionID != "" && len(page.Items) == 0 {
		return page, core.ErrNotFound
	}
	return page, nil
}

func (db sqlReader) sessionSummaries(engine *Engine, headers []sessionHeader) ([]SessionSummary, error) {
	items := make([]SessionSummary, len(headers))
	if len(headers) == 0 {
		return items, nil
	}
	ids := make([]string, len(headers))
	positions := make(map[string]int, len(headers))
	busy := make(map[string]string, len(headers))
	ceilings := make(map[string]core.AccessMode)
	for i, h := range headers {
		if !validIndexID(h.ID) {
			return nil, store.ErrIndexCorrupt
		}
		ids[i], positions[h.ID] = h.ID, i
		row := h.view()
		busy[h.ID] = row.Busy
		if row.HistoryOnly {
			// LatestRuns can still identify the occupying run if the frozen
			// tools are incompatible with this version of the app.
			var state struct{ Busy string }
			if json.Unmarshal(h.Runtime, &state) == nil {
				busy[h.ID] = state.Busy
			}
		}
		if engine == nil {
			row.AccessMode = "" // No effective permission can be inferred from disk.
			row.ContextTokens = contextTokens(row.ModelID, row.ContextAnchor)
			items[i].SessionInfo = row.SessionInfo
			continue
		}
		mode, ok := ceilings[row.Scope]
		if !ok {
			var err error
			mode, err = scopedMode(db, row.Scope, engine.cfg.Mode)
			if err != nil {
				return nil, err
			}
			ceilings[row.Scope] = mode
		}
		row.AccessMode = limitMode(mode, row.AccessMode)
		items[i].SessionInfo = engine.sessionInfo(row)
		items[i].Verified = true
	}
	// Only rank headers from this page. Load runtime JSON (including the
	// event cursor and approval fields) for at most one winner per session.
	var rows []struct {
		ID, State string
		SessionID string     `sql:"session_id"`
		Started   *time.Time `sql:"started_at"`
	}
	err := db.tx.Client.Run.Query().Where(run.SessionIDIn(ids...)).
		Select(run.FieldID, run.FieldSessionID, run.FieldState, run.FieldStartedAt).Scan(db.tx.Ctx, &rows)
	if err != nil {
		return nil, err
	}
	best := make(map[string]runKey, len(headers))
	for _, h := range rows {
		v := runRow{Run: Run{ID: h.ID, SessionID: h.SessionID, State: h.State}}
		if h.Started != nil {
			v.Started = h.Started.UTC()
		}
		key := runKeyOf(v, busy[h.SessionID])
		if prior, ok := best[h.SessionID]; !ok || key.after(prior) {
			best[h.SessionID] = key
		}
	}
	if len(best) == 0 {
		return items, nil
	}
	winners := make([]string, 0, len(best))
	for _, key := range best {
		winners = append(winners, key.id)
	}
	err = visitSQLRunIndex(db, db.tx.Client.Run.Query().Where(run.IDIn(winners...)), func(row runRow, _ bool) {
		items[positions[row.SessionID]].Run = row.Run
	})
	return items, err
}
