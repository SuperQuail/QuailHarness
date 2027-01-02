package store

import (
	"bytes"
	"database/sql"
	"errors"
	"testing"
	"time"

	"entgo.io/ent/dialect"

	"github.com/superquail/quailharness/app/internal/store/ent"
	"github.com/superquail/quailharness/app/internal/store/ent/session"
)

func openTestStore(t *testing.T, dir string) *SQL {
	t.Helper()
	db, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func transact(t *testing.T, db *SQL, readOnly bool, fn func(*Tx) error) {
	t.Helper()
	if err := db.Transact(t.Context(), readOnly, fn); err != nil {
		t.Fatal(err)
	}
}

func TestEntPartialUpdateAndTypedColumns(t *testing.T) {
	db := openTestStore(t, t.TempDir())
	ctx := t.Context()
	created := time.Date(2026, 1, 3, 1, 0, 1, 128999123, time.UTC)
	state := []byte(`{"number":9007199254740993}`)
	blob := []byte{0, 1, 2, 3, 254, 255}
	transact(t, db, false, func(tx *Tx) error {
		if err := tx.Client.Session.Create().SetID("s").SetScope("test").SetTitle("initial").
			SetAccessMode("read_only").SetControlVersion(9).SetTemporary(true).SetCreatedAt(created).
			SetRuntimeState(state).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Client.Session.UpdateOneID("s").SetTitle("updated").AddVersion(1).Exec(ctx); err != nil {
			return err
		}
		return tx.RecordPut("bin", "k", blob)
	})
	transact(t, db, true, func(tx *Tx) error {
		s, err := tx.Client.Session.Query().Where(session.IDEQ("s"), session.TemporaryEQ(true), session.ParentIDIsNil()).Only(ctx)
		if err != nil {
			return err
		}
		if !s.CreatedAt.Equal(created) || s.Version != 2 || s.Title != "updated" || s.ControlVersion != 9 || !bytes.Equal(s.RuntimeState, state) {
			t.Errorf("partial update: %+v", s)
		}
		got, ok, err := tx.RecordGet("bin", "k")
		if err != nil || !ok || !bytes.Equal(got, blob) {
			t.Errorf("record: %v %v %v", got, ok, err)
		}
		return nil
	})
	err := db.Transact(ctx, false, func(tx *Tx) error {
		if err := tx.RecordPut("bin", "k", nil); err != nil {
			return err
		}
		return tx.Client.Session.Create().SetID("").Exec(ctx)
	})
	if !ent.IsValidationError(err) {
		t.Fatalf("expected Ent validation error, got %v", err)
	}
	transact(t, db, false, func(tx *Tx) error {
		got, ok, err := tx.RecordGet("bin", "k")
		if err != nil || !ok || !bytes.Equal(got, blob) {
			t.Fatalf("write survived rollback: %v %v %v", got, ok, err)
		}
		return tx.RecordPut("bin", "k", nil)
	})
	transact(t, db, true, func(tx *Tx) error {
		row, err := tx.Client.Record.Get(ctx, recordID("bin", "k"))
		if err != nil {
			return err
		}
		if row.Version != 2 || recordBytes(row) != nil {
			t.Errorf("unexpected record after clear: %v", row)
		}
		return nil
	})
}

func TestRecordsAndOpenDB(t *testing.T) {
	rawDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	rawDB.SetMaxOpenConns(1)
	db, err := OpenDB(t.Context(), "sqlite3", rawDB)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("rollback")
	if err := db.Transact(t.Context(), false, func(tx *Tx) error {
		if err := tx.RecordPut("bucket", "k", []byte("temp")); err != nil {
			return err
		}
		return stop
	}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	transact(t, db, false, func(tx *Tx) error {
		if _, ok, err := tx.RecordGet("bucket", "k"); err != nil || ok {
			t.Fatalf("uncommitted value survived rollback: %v %v", ok, err)
		}
		if err := tx.RecordPut("bucket", "k", []byte("committed")); err != nil {
			return err
		}
		return tx.RecordPut("bucket", "nilval", nil)
	})
	transact(t, db, true, func(tx *Tx) error {
		all, err := tx.RecordList("bucket")
		if err != nil || len(all) != 2 || string(all["k"]) != "committed" || all["nilval"] != nil {
			t.Fatalf("unexpected records: %#v %v", all, err)
		}
		return nil
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// OpenDB must not close a caller-owned *sql.DB.
	if err := rawDB.PingContext(t.Context()); err != nil {
		t.Fatalf("caller db closed: %v", err)
	}
	if _, err := OpenDB(t.Context(), "oracle", rawDB); err == nil {
		t.Fatal("accepted unsupported dialect")
	}
}

func TestSQLiteReopenKeepsSchema(t *testing.T) {
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	open := func() {
		t.Helper()
		db, err := OpenDB(t.Context(), dialect.SQLite, raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	version := func() int {
		t.Helper()
		var n int
		if err := raw.QueryRow("PRAGMA schema_version").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	open()
	initial := version()
	open()
	if got := version(); got != initial {
		t.Fatalf("unchanged schema was rewritten on reopen: %d -> %d", initial, got)
	}
	// An actual schema change must still be detected and repaired by Ent.
	if _, err := raw.Exec("DROP INDEX run_session_id_started_at_id_state"); err != nil {
		t.Fatal(err)
	}
	open()
	var name string
	if err := raw.QueryRow("SELECT name FROM sqlite_schema WHERE type='index' AND name='run_session_id_started_at_id_state'").Scan(&name); err != nil {
		t.Fatalf("missing index was not restored: %v", err)
	}
}

func TestNormalizeDialect(t *testing.T) {
	cases := map[string]string{
		"sqlite":     dialect.SQLite,
		"sqlite3":    dialect.SQLite,
		"postgres":   dialect.Postgres,
		"postgresql": dialect.Postgres,
		"pgx":        dialect.Postgres,
		"mysql":      dialect.MySQL,
		"mariadb":    dialect.MySQL,
	}
	for in, want := range cases {
		got, err := NormalizeDialect(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeDialect(%q) = (%q, %v), want %q", in, got, err, want)
		}
	}
}
