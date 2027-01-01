// Package store contains the multi-database Ent adapter for App.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/schema/field"
	_ "modernc.org/sqlite"

	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/app/internal/store/ent/migrate"
	"github.com/superquail/quailharness/internal/startuptrace"
)

const DefaultReaders = 4

var ErrBusy = errors.New("file lock in use")

// SQL wraps an Ent-migrated *sql.DB for SQLite, PostgreSQL, or MySQL.
type SQL struct {
	client  *ent.Client
	dialect string
	readers *ent.Client
	Root    *os.Root
	writer  *sql.DB // only for a local WAL pool owned by this store
}

// NormalizeDialect maps common driver names to an Ent SQL dialect.
func NormalizeDialect(name string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "sqlite", "sqlite3":
		return dialect.SQLite, nil
	case "postgres", "postgresql", "pgx":
		return dialect.Postgres, nil
	case "mysql", "mariadb":
		return dialect.MySQL, nil
	default:
		return "", fmt.Errorf("unsupported SQL dialect %q", name)
	}
}

// OpenDB migrates App's Ent tables on an existing database connection.
// The caller retains ownership of db and is responsible for closing it.
func OpenDB(ctx context.Context, sqlDialect string, db *sql.DB) (*SQL, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("nil database handle")
	}
	d, err := NormalizeDialect(sqlDialect)
	if err != nil {
		return nil, err
	}
	client, err := migrateDB(ctx, d, db)
	if err != nil {
		return nil, err
	}
	return &SQL{client: client, dialect: d}, nil
}

// Open serializes schema changes, then releases the startup lock. Each
// process has one IMMEDIATE writer and independent read-only WAL snapshots.
func Open(ctx context.Context, dir string) (*SQL, error) { return OpenPool(ctx, dir, DefaultReaders) }

func OpenPool(ctx context.Context, dir string, readers int) (*SQL, error) {
	defer startuptrace.Start("db_open")()
	if readers < 1 {
		return nil, fmt.Errorf("invalid reader count")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	expected, _ := ctx.Value(recoveryIndexKey{}).(os.FileInfo)
	if expected != nil {
		if err := VerifyIndex(dir, expected); err != nil {
			return nil, err
		}
	} else if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			root.Close()
		}
	}()
	lock, err := root.OpenFile("quail.lock", os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = tryLock(lock)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrBusy) || time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	path := filepath.ToSlash(filepath.Join(dir, "quail.db"))
	if path[0] != '/' {
		path = "/" + path
	}
	openPool := func(settings string, limit int) (*sql.DB, error) {
		uri := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&" + settings}
		db, err := sql.Open("sqlite", uri.String())
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(limit)
		db.SetMaxIdleConns(limit)
		return db, nil
	}
	mode := ""
	if expected != nil {
		if err := VerifyIndex(dir, expected); err != nil {
			return nil, err
		}
		mode = "mode=rw&"
	}
	writer, err := openPool(mode+"_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=wal_autocheckpoint(1000)", 1)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !success {
			writer.Close()
		}
	}()
	var journal string
	if err = writer.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		return nil, err
	}
	if !strings.EqualFold(journal, "wal") {
		return nil, fmt.Errorf("sqlite: expected WAL, got %q", journal)
	}
	client, err := migrateDB(ctx, dialect.SQLite, writer)
	if err != nil {
		return nil, err
	}
	reader, err := openPool("mode=ro&_pragma=query_only(1)", readers)
	if err != nil {
		return nil, err
	}
	if err = reader.PingContext(ctx); err != nil {
		reader.Close()
		return nil, err
	}
	success = true
	return &SQL{client: client, readers: ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, reader))), dialect: dialect.SQLite, Root: root, writer: writer}, nil
}

func migrateDB(ctx context.Context, d string, db *sql.DB) (*ent.Client, error) {
	defer startuptrace.Start("migration")()
	if d == dialect.SQLite {
		if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
			return nil, fmt.Errorf("enable sqlite foreign_keys: %w", err)
		}
	}
	client := ent.NewClient(ent.Driver(entsql.OpenDB(d, db)))
	// Atlas annotates tables in place. Keep the generated descriptors immutable
	// when independent hosts migrate different databases concurrently.
	tables, err := schema.CopyTables(migrate.Tables)
	if err == nil && d == dialect.SQLite {
		// Ent wraps Expr in parentheses, which SQLite strips when reporting
		// the default. Use Ent's unquoted time default so reopening a workspace
		// does not rebuild every table for (CURRENT_TIMESTAMP) vs CURRENT_TIMESTAMP.
		for _, table := range tables {
			for _, col := range table.Columns {
				if col.Type == field.TypeTime && col.Default == schema.Expr("CURRENT_TIMESTAMP") {
					col.Default = "CURRENT_TIMESTAMP"
				}
			}
		}
	}
	if err == nil {
		err = migrate.Create(ctx, client.Schema, tables, migrate.WithForeignKeys(false))
	}
	if err != nil {
		return nil, fmt.Errorf("migrate core store (%s): %w", d, err)
	}
	return client, nil
}

func (s *SQL) Dialect() string { return s.dialect }

func (s *SQL) Close() error {
	var errs []error
	if s.writer != nil {
		// The last connection is read-only, so it cannot checkpoint the WAL.
		// Let SQLite trim it before the next cold sidebar read. A peer may
		// still hold a snapshot or a write lock, in which case leave it alone.
		_, _ = s.writer.Exec("PRAGMA busy_timeout=0; PRAGMA wal_checkpoint(TRUNCATE)")
		errs = append(errs, s.client.Close())
	}
	if s.readers != nil {
		errs = append(errs, s.readers.Close())
	}
	if s.Root != nil {
		errs = append(errs, s.Root.Close())
	}
	return errors.Join(errs...)
}

// Tx exposes only the scoped client, never the commit/rollback handle.
type Tx struct {
	Ctx           context.Context
	Client        *ent.Client
	Root          *os.Root
	AfterCommit   []func()
	AfterRollback []func()
}

func (s *SQL) Transact(ctx context.Context, readOnly bool, apply func(*Tx) error) error {
	client := s.client
	if readOnly && s.readers != nil {
		// Protect files referenced by older WAL snapshots against unlink only.
		guard, err := s.Root.OpenFile("readers.lock", os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return err
		}
		defer guard.Close()
		for {
			err = lockFile(guard, false)
			if err == nil {
				break
			}
			if !errors.Is(err, ErrBusy) {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
			}
		}
		client = s.readers
	}
	tx, err := client.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		return err
	}
	scope := &Tx{Ctx: ctx, Client: tx.Client(), Root: s.Root}
	defer func() {
		if tx.Rollback() == nil {
			for i := len(scope.AfterRollback) - 1; i >= 0; i-- {
				scope.AfterRollback[i]()
			}
		}
	}()
	if err := apply(scope); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if readOnly {
		return nil
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, after := range scope.AfterCommit {
		after()
	}
	return nil
}

// Collect runs after an indexed file has been retired. Never wait for a
// snapshot while holding a writer transaction. A later open retries cleanup.
func Collect(root *os.Root, path string) error {
	guard, err := root.OpenFile("readers.lock", os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer guard.Close()
	if err = tryLock(guard); err != nil {
		return err
	}
	return root.Remove(path)
}
