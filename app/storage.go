package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"

	"entgo.io/ent/dialect"
	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/core"
)

// NewMemoryStore returns an isolated, transactional store with no filesystem
// dependencies. Each call starts with an empty set of buckets.
func NewMemoryStore() Store {
	return &recordStore{memory: make(buckets)}
}

// OpenSQLite opens a local WAL store with project-scoped JSONL transcripts.
// Multiple processes may share the directory. The caller owns the io.Closer.
func OpenSQLite(ctx context.Context, dataDir string) (Store, error) {
	return openSQLite(ctx, dataDir, 0)
}

func openSQLite(ctx context.Context, dataDir string, readers int) (Store, error) {
	if dataDir == "" || readers < 0 {
		return nil, fmt.Errorf("%w: invalid directory or SQLite reader count", core.ErrInvalid)
	}
	if readers == 0 {
		readers = store.DefaultReaders
	}
	db, err := store.OpenPool(ctx, dataDir, readers)
	if errors.Is(err, store.ErrBusy) {
		return nil, fmt.Errorf("%w: data directory is locked", core.ErrBusy)
	}
	if err != nil {
		return nil, err
	}
	st := &recordStore{gate: make(chan struct{}, 1), db: db}
	if err := st.initializeTranscripts(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return st, nil
}

// OpenSQL migrates App's Ent tables on an existing database connection for
// SQLite ("sqlite"/"sqlite3"), PostgreSQL ("postgres"/"pgx"), or MySQL ("mysql").
// The caller retains ownership of db and is responsible for closing it.
func OpenSQL(ctx context.Context, sqlDialect string, db *sql.DB) (Store, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", core.ErrInvalid)
	}
	s, err := store.OpenDB(ctx, sqlDialect, db)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", core.ErrInvalid, err)
	}
	rs := &recordStore{db: s}
	if s.Dialect() == dialect.SQLite {
		rs.gate = make(chan struct{}, 1)
	}
	return rs, nil
}

// recordStore implements Store over an in-memory map or an Ent client.
// Do not re-enter the same store from a callback or retain Reader/Transaction.
type recordStore struct {
	mu     sync.RWMutex
	gate   chan struct{}
	db     *store.SQL
	memory buckets
	closed bool
}

func (s *recordStore) acquireGate(ctx context.Context) error {
	if s.gate == nil {
		return ctx.Err()
	}
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *recordStore) releaseGate() {
	if s.gate != nil {
		<-s.gate
	}
}

func (s *recordStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.memory = nil
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func (s *recordStore) View(ctx context.Context, fn func(Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.db != nil {
		if s.db.Root == nil {
			if err := s.acquireGate(ctx); err != nil {
				return err
			}
			defer s.releaseGate()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.closed {
			return os.ErrClosed
		}
		return s.db.Transact(ctx, true, func(tx *store.Tx) error {
			return fn(sqlReader{tx})
		})
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return os.ErrClosed
	}
	tx := &memoryTx{ctx: ctx, data: s.memory}
	defer func() { tx.data = nil }()
	return fn(struct{ Reader }{tx})
}

func (s *recordStore) Update(ctx context.Context, fn func(Transaction) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.db != nil {
		if err := s.acquireGate(ctx); err != nil {
			return err
		}
		defer s.releaseGate()
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		if s.closed {
			return os.ErrClosed
		}
		return s.db.Transact(ctx, false, func(tx *store.Tx) error {
			return fn(sqlTx{sqlReader{tx}})
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed {
		return os.ErrClosed
	}
	tx := &memoryTx{ctx: ctx, data: s.memory}
	defer func() { tx.data = nil }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tx.commit()
	return nil
}

type buckets map[string]map[string][]byte

// Stage only changed keys. A nil pointer is a deletion, distinct from a stored
// nil slice. Returning an error or panicking discards the whole write set.
type memoryTx struct {
	ctx     context.Context
	data    buckets
	changes map[string]map[string]*[]byte
}

func (t *memoryTx) check() error {
	if t.data == nil {
		return sql.ErrTxDone
	}
	return t.ctx.Err()
}

func (t *memoryTx) Get(bucket, key string) ([]byte, error) {
	if err := t.check(); err != nil {
		return nil, err
	}
	if p, ok := t.changes[bucket][key]; ok {
		if p == nil {
			return nil, core.ErrNotFound
		}
		return bytes.Clone(*p), nil
	}
	value, ok := t.data[bucket][key]
	if !ok {
		return nil, core.ErrNotFound
	}
	return bytes.Clone(value), nil
}

func (t *memoryTx) List(bucket string) (map[string][]byte, error) {
	if err := t.check(); err != nil {
		return nil, err
	}
	result := make(map[string][]byte, len(t.data[bucket]))
	for k, v := range t.data[bucket] {
		result[k] = bytes.Clone(v)
	}
	for k, p := range t.changes[bucket] {
		if p == nil {
			delete(result, k)
		} else {
			result[k] = bytes.Clone(*p)
		}
	}
	return result, nil
}

func (t *memoryTx) Put(bucket, key string, data []byte) error {
	value := bytes.Clone(data)
	return t.stage(bucket, key, &value)
}

func (t *memoryTx) Delete(bucket, key string) error {
	return t.stage(bucket, key, nil)
}

func (t *memoryTx) stage(bucket, key string, v *[]byte) error {
	if err := t.check(); err != nil {
		return err
	}
	if t.changes == nil {
		t.changes = make(map[string]map[string]*[]byte)
	}
	if t.changes[bucket] == nil {
		t.changes[bucket] = make(map[string]*[]byte)
	}
	t.changes[bucket][key] = v
	return nil
}

func (t *memoryTx) commit() {
	for bucket, keys := range t.changes {
		rows := t.data[bucket]
		if rows == nil {
			rows = make(map[string][]byte)
		}
		for k, p := range keys {
			if p == nil {
				delete(rows, k)
			} else {
				rows[k] = *p
			}
		}
		if len(rows) == 0 {
			delete(t.data, bucket)
		} else {
			t.data[bucket] = rows
		}
	}
}
