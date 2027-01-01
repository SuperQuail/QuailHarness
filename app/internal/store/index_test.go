package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/superquail/quailharness/app/internal/store/ent/session"
	"github.com/superquail/quailharness/core"
)

func indexFiles(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]int64)
	for _, file := range files {
		info, err := file.Info()
		if err != nil {
			t.Fatal(err)
		}
		out[file.Name()] = info.Size()
	}
	return out
}

func TestIndexReadOnlyWAL(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "a # % 工作区")
	writer, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	transact(t, writer, false, func(tx *Tx) error {
		return tx.Client.Session.Create().SetID("one").SetTitle("first").Exec(ctx)
	})
	// Hold the migration lock and an independent writer during the snapshot.
	guard, err := writer.Root.Open("quail.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	if err = tryLock(guard); err != nil {
		t.Fatal(err)
	}
	wal, err := os.Stat(filepath.Join(dir, "quail.db-wal"))
	if err != nil || wal.Size() == 0 {
		t.Fatalf("expected uncheckpointed WAL: %v", err)
	}
	get := func(tx *Tx, want string) error {
		if tx.Root != nil {
			t.Fatal("snapshot has transcript access")
		}
		got, err := tx.Client.Session.Query().Where(session.IDEQ("one")).Only(ctx)
		if err != nil {
			return err
		}
		if got.Title != want {
			t.Fatalf("title = %q, want %q", got.Title, want)
		}
		return nil
	}
	_, err = ReadIndex(ctx, dir, func(tx *Tx) error {
		if err := get(tx, "first"); err != nil {
			return err
		}
		transact(t, writer, false, func(w *Tx) error {
			return w.Client.Session.UpdateOneID("one").SetTitle("second").Exec(ctx)
		})
		return get(tx, "first")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ReadIndex(ctx, dir, func(tx *Tx) error {
		return tx.Client.Session.Create().SetID("forbidden").Exec(ctx)
	}); err == nil {
		t.Fatal("reader accepted a write")
	}
	if err := guard.Close(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	before := indexFiles(t, dir)
	if size := before["quail.db-wal"]; size != 0 {
		t.Fatalf("last writer left %d bytes for each cold index open to recover", size)
	}
	if _, err = ReadIndex(ctx, dir, func(tx *Tx) error { return get(tx, "second") }); err != nil {
		t.Fatal(err)
	}
	if after := indexFiles(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatalf("cold read changed directory: %v -> %v", before, after)
	}
}

func TestIndexSnapshotSurvivesWriterClose(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	writer, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	transact(t, writer, false, func(tx *Tx) error {
		return tx.Client.Session.Create().SetID("one").SetTitle("first").Exec(ctx)
	})
	check := func(tx *Tx, title string) error {
		row, err := tx.Client.Session.Get(ctx, "one")
		if err == nil && row.Title != title {
			t.Errorf("title = %q, want %q", row.Title, title)
		}
		return err
	}
	_, err = ReadIndex(ctx, dir, func(tx *Tx) error {
		if err := check(tx, "first"); err != nil {
			return err
		}
		transact(t, writer, false, func(w *Tx) error {
			return w.Client.Session.UpdateOneID("one").SetTitle("second").Exec(ctx)
		})
		if err := writer.Close(); err != nil {
			return err
		}
		return check(tx, "first")
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadIndex(ctx, dir, func(tx *Tx) error { return check(tx, "second") }); err != nil {
		t.Fatal(err)
	}
}

func TestIndexBusyRetriesWholeSnapshot(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	writer := openTestStore(t, dir)
	// Obtain a real driver BUSY on a separate file without racing a timer.
	locks, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer locks.Close()
	conn, err := locks.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	_, busy := locks.ExecContext(ctx, "BEGIN IMMEDIATE")
	if se, ok := busy.(*sqlite.Error); !ok || se.Code() != sqlite3.SQLITE_BUSY {
		t.Fatalf("expected SQLite BUSY, got %v", busy)
	}
	calls, rollbacks := 0, 0
	_, err = ReadIndex(ctx, dir, func(tx *Tx) error {
		calls++
		count, err := tx.Client.Session.Query().Count(tx.Ctx)
		if err != nil {
			return err
		}
		if calls == 1 {
			tx.AfterRollback = append(tx.AfterRollback, func() { rollbacks++ })
			transact(t, writer, false, func(w *Tx) error {
				return w.Client.Session.Create().SetID("new").Exec(ctx)
			})
			return busy
		}
		if rollbacks != 1 || count != 1 {
			t.Fatal("previous snapshot was not released", rollbacks, count)
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatal(calls, err)
	}
	for _, failure := range []error{ErrBusy, core.ErrConflict, ErrIndexCorrupt, errors.Join(busy, os.ErrPermission), errors.Join(busy, core.ErrConflict)} {
		calls = 0
		_, err = ReadIndex(ctx, dir, func(*Tx) error { calls++; return failure })
		if !errors.Is(err, failure) || calls != 1 {
			t.Fatal("retried permanent error", failure, calls, err)
		}
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	calls = 0
	_, err = ReadIndex(cancelCtx, dir, func(*Tx) error { calls++; cancel(); return busy })
	if calls != 1 || !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation", calls, err)
	}
	calls = 0
	file, err := ReadIndex(ctx, dir, func(*Tx) error { calls++; return busy })
	if calls != 16 || file != nil || !errors.Is(err, ErrBusy) || !errors.Is(err, ErrIndexUnavailable) || errors.Is(err, ErrIndexAbsent) {
		t.Fatal("unbounded or hidden BUSY", calls, file, err)
	}
}

// Expiring the BUSY budget must not cancel healthy work. Model the
// overlapping recovery probe and list request without a large WAL or races.
func TestIndexReadPastRetryBudget(t *testing.T) {
	dir := t.TempDir()
	if err := openTestStore(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"slow-read", "peer", "caller-deadline"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
				defer cancel()
				if scenario == "peer" {
					ready := make(chan struct{})
					openingIndexes.Store(dir, ready)
					defer openingIndexes.Delete(dir)
					time.AfterFunc(4*time.Second, func() { close(ready) })
				}
				calls := 0
				file, err := ReadIndex(ctx, dir, func(tx *Tx) error {
					calls++
					if scenario == "caller-deadline" {
						<-tx.Ctx.Done()
						return tx.Ctx.Err()
					}
					time.Sleep(4 * time.Second)
					_, err := tx.Client.Session.Query().Count(tx.Ctx)
					return err
				})
				if scenario == "caller-deadline" {
					if calls != 1 || file != nil || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() == nil {
						t.Fatal("wrong deadline", calls, err, ctx.Err())
					}
				} else if err != nil || file == nil || calls != 1 {
					t.Fatal("healthy read interrupted", calls, err)
				}
			})
		})
	}
}

func TestIndexOpeningWait(t *testing.T) {
	dir := t.TempDir()
	if err := openTestStore(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"cancel", "timeout", "caller-timeout", "replace"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ready := make(chan struct{})
				openingIndexes.Store(dir, ready)
				defer openingIndexes.Delete(dir)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if scenario == "caller-timeout" {
					var stop context.CancelFunc
					ctx, stop = context.WithTimeout(ctx, 3*time.Second)
					defer stop()
				}
				done := make(chan error, 1)
				go func() {
					_, err := ReadIndex(ctx, dir, func(*Tx) error { return errors.New("unexpected read") })
					done <- err
				}()
				synctest.Wait()
				want := context.Canceled
				switch scenario {
				case "cancel":
					cancel()
				case "timeout", "caller-timeout":
					want = context.DeadlineExceeded
					limit := 10 * time.Second
					if scenario == "caller-timeout" {
						limit = 3 * time.Second
					}
					time.Sleep(limit - time.Millisecond)
					synctest.Wait()
					if len(done) != 0 {
						t.Fatal("wait expired early")
					}
					time.Sleep(time.Millisecond)
					synctest.Wait()
					if len(done) != 1 {
						t.Fatal("wait exceeded its deadline")
					}
				case "replace":
					want = ErrIndexUnavailable
					path := filepath.Join(dir, "quail.db")
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(path, path+".old"); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Fatal(err)
					}
					close(ready)
				}
				if err := <-done; !errors.Is(err, want) || errors.Is(err, ErrIndexAbsent) {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestIndexRecoveryRejectsReplacement(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	db, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := CheckIndexFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx = RequireExistingIndex(ctx, file)
	path := filepath.Join(dir, "quail.db")
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	for _, replace := range []bool{false, true} {
		if replace {
			data, err := os.ReadFile(path + ".moved")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		before := indexFiles(t, dir)
		if db, err := Open(ctx, dir); !errors.Is(err, ErrIndexUnavailable) {
			if db != nil {
				db.Close()
			}
			t.Fatalf("opened missing or replaced index: %v", err)
		}
		if after := indexFiles(t, dir); !reflect.DeepEqual(before, after) {
			t.Fatal("changed replacement", before, after)
		}
	}
}

func TestIndexAbsentDamagedUnverifiable(t *testing.T) {
	dir := t.TempDir()
	read := func(ctx context.Context, path string, want error) {
		t.Helper()
		_, err := ReadIndex(ctx, path, func(*Tx) error { return errors.New("unexpected snapshot") })
		if !errors.Is(err, want) {
			t.Fatalf("%s: got %v, want %v", path, err, want)
		}
	}
	read(t.Context(), filepath.Join(dir, "absent"), ErrIndexAbsent)
	read(t.Context(), dir, ErrIndexAbsent)
	if got := indexFiles(t, dir); len(got) != 0 {
		t.Fatal(got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	read(ctx, dir, context.Canceled)
	if err := os.WriteFile(filepath.Join(dir, "quail.db-wal"), []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	read(t.Context(), dir, ErrIndexUnavailable)
	for _, data := range [][]byte{nil, []byte("short"), make([]byte, 4096)} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "quail.db"), data, 0600); err != nil {
			t.Fatal(err)
		}
		before := indexFiles(t, dir)
		read(t.Context(), dir, ErrIndexCorrupt)
		if after := indexFiles(t, dir); !reflect.DeepEqual(before, after) {
			t.Fatal(before, after)
		}
	}
}
