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
	"sync"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/app/internal/store/ent/migrate"
	"github.com/superquail/quailharness/internal/startuptrace"
)

var (
	ErrIndexAbsent      = errors.New("workspace has no index yet")
	ErrIndexCorrupt     = errors.New("damaged workspace index")
	ErrIndexUnavailable = errors.New("cannot verify workspace index")
)

// CheckIndexFiles never creates a directory or a lock. An empty engine
// directory can be left by Runner alone. Any other residue without a database
// is ambiguous and must not be silently replaced by a fresh database.
func CheckIndexFiles(dir string) (os.FileInfo, error) {
	if !filepath.IsAbs(dir) {
		return nil, os.ErrInvalid
	}
	d, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrIndexAbsent
	}
	if err != nil {
		return nil, errors.Join(ErrIndexUnavailable, err)
	}
	if !d.IsDir() || d.Mode()&os.ModeSymlink != 0 {
		return nil, errors.Join(ErrIndexUnavailable, os.ErrPermission)
	}
	var db os.FileInfo
	for _, name := range []string{"quail.db", "quail.db-wal", "quail.db-shm", "quail.db-journal", "quail.lock", "readers.lock", "owners"} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, errors.Join(ErrIndexUnavailable, err)
		}
		if name == "owners" {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return nil, errors.Join(ErrIndexUnavailable, os.ErrPermission)
			}
			continue
		}
		if !info.Mode().IsRegular() || !singleLink(path, info) {
			return nil, errors.Join(ErrIndexUnavailable, os.ErrPermission)
		}
		if name == "quail.db" {
			db = info
		}
	}
	if db == nil {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			return nil, errors.Join(ErrIndexUnavailable, err)
		}
		return nil, ErrIndexAbsent
	}
	if db.Size() < 100 { // SQLite database header, including an interrupted create.
		return nil, ErrIndexCorrupt
	}
	return db, nil
}

type recoveryIndexKey struct{}

// RequireExistingIndex prevents a delayed background open from creating a
// new database if the selected one has since disappeared or been replaced.
func RequireExistingIndex(ctx context.Context, file os.FileInfo) context.Context {
	return context.WithValue(ctx, recoveryIndexKey{}, file)
}

func VerifyIndex(dir string, file os.FileInfo) error {
	current, err := CheckIndexFiles(dir)
	if errors.Is(err, ErrIndexAbsent) {
		// A previously identified database cannot become a fresh workspace.
		return ErrIndexUnavailable
	}
	if err != nil || !os.SameFile(file, current) {
		return errors.Join(ErrIndexUnavailable, err)
	}
	return nil
}

// Only coordinate the first schema read, never share transactions or results.
var openingIndexes sync.Map // absolute directory -> chan struct{}

// ReadIndex may replay read in a fresh snapshot during WAL recovery. Callers
// must discard any partial result on each invocation. No writer or migration.
func ReadIndex(ctx context.Context, dir string, read func(*Tx) error) (os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before, err := CheckIndexFiles(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.ToSlash(filepath.Join(dir, "quail.db"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	// BUSY_RECOVERY can bypass SQLite's busy handler. Bound admission of
	// retries, not an in-flight schema scan or a healthy snapshot read.
	retryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ready := make(chan struct{})
	opened := func() {}
	if current, loaded := openingIndexes.LoadOrStore(dir, ready); loaded {
		// A peer rebuilding a large WAL may make progress for longer than
		// the BUSY budget. Limit only the wait for its first schema check.
		wait, stop := context.WithTimeout(ctx, 10*time.Second)
		select {
		case <-wait.Done():
			stop()
			return nil, wait.Err()
		case <-current.(chan struct{}):
			stop()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := VerifyIndex(dir, before); err != nil {
			return nil, err
		}
	} else {
		opened = sync.OnceFunc(func() {
			openingIndexes.Delete(dir)
			close(ready)
		})
		defer opened()
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=trusted_schema(0)&_pragma=busy_timeout(0)"}
	defer startuptrace.Start("db_readonly_open")()
	delay := 2 * time.Millisecond
	for attempt := 1; ; attempt++ {
		err = readIndexOnce(ctx, uri.String(), opened, read)
		if ctx.Err() != nil {
			return nil, errors.Join(ctx.Err(), indexError(err))
		}
		if err == nil {
			break
		}
		// Match only a driver error, before indexError joins in ErrBusy. A
		// joined permission, identity, lock or domain error is never retried.
		se, ok := err.(*sqlite.Error)
		if !ok || (se.Code() != sqlite3.SQLITE_BUSY && se.Code() != sqlite3.SQLITE_BUSY_RECOVERY) || attempt >= 16 {
			return nil, indexError(err)
		}
		select {
		case <-retryCtx.Done():
			return nil, errors.Join(retryCtx.Err(), indexError(err))
		case <-time.After(delay):
		}
		delay = min(2*delay, 128*time.Millisecond)
		if err := VerifyIndex(dir, before); err != nil {
			return nil, err
		}
		if retryCtx.Err() != nil {
			return nil, errors.Join(retryCtx.Err(), indexError(err))
		}
	}
	after, err := os.Lstat(filepath.Join(dir, "quail.db"))
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.Join(ErrIndexUnavailable, err)
	}
	return before, ctx.Err()
}

func readIndexOnce(ctx context.Context, uri string, opened func(), read func(*Tx) error) error {
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := checkIndexSchema(ctx, db); err != nil {
		return err
	}
	opened()
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	view := SQL{client: client, dialect: dialect.SQLite}
	return view.Transact(ctx, true, read)
}

// Never hand a foreign or partially built schema to automatic recovery.
// These are SQLite catalog checks only. Domain reads go through Ent.
func checkIndexSchema(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA table_list")
	if err != nil {
		return err
	}
	defer rows.Close()
	tables := make(map[string]int)
	for rows.Next() {
		var schema, name, kind string
		var columns, withoutRowID, strict int
		if err := rows.Scan(&schema, &name, &kind, &columns, &withoutRowID, &strict); err != nil {
			return err
		}
		if schema == "main" && kind == "table" {
			tables[name] = columns
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, table := range migrate.Tables {
		if tables[table.Name] < len(table.Columns) {
			return fmt.Errorf("%w: missing or incomplete %s", ErrIndexUnavailable, table.Name)
		}
	}
	return nil
}

func indexError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff {
		case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
			return errors.Join(ErrIndexCorrupt, err)
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			return errors.Join(ErrIndexUnavailable, ErrBusy, err)
		default:
			return errors.Join(ErrIndexUnavailable, err)
		}
	}
	return err
}
