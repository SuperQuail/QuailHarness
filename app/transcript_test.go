package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func transcriptPath(t *testing.T, e *Engine, sid string) string {
	t.Helper()
	head, err := read[transcriptHead](t.Context(), e, "transcripts", sid)
	if err != nil {
		t.Fatal(err)
	}
	path, err := head.path()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(e.cfg.DataDir, path)
}

func checkTranscript(t *testing.T, path string, want int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(data, []byte{'\n'})
	if len(lines) != want+1 || len(lines[want]) != 0 {
		t.Fatalf("unexpected JSONL line count %d", len(lines))
	}
	prev := ""
	for i, line := range lines[:want] {
		var record transcriptLine
		if err := json.Unmarshal(line, &record); err != nil || record.Parent != prev || record.UUID == "" || record.Session == "" || (i == 0) != (record.Type == "session") {
			t.Fatalf("invalid record %d: %v", i, err)
		}
		prev = record.UUID
	}
}

func assertIndexOnly(t *testing.T, dir string) {
	t.Helper()
	db := inspectDB(t, dir)
	defer db.Close()
	for _, q := range []string{
		"SELECT count(*) FROM quail_messages WHERE instr(CAST(body AS TEXT), 'transcript-secret')>0",
		"SELECT count(*) FROM quail_runs WHERE instr(CAST(runtime_state AS TEXT), 'transcript-secret')>0",
		"SELECT count(*) FROM quail_records WHERE instr(CAST(data AS TEXT), 'transcript-secret')>0",
		"SELECT count(*) FROM quail_events WHERE instr(CAST(payload AS TEXT), 'transcript-secret')>0",
	} {
		if scalar(t, db, q) != 0 {
			t.Errorf("plaintext in %s", q)
		}
	}
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatal(mode, err)
	}
}

func TestJSONLAppendEditRollbackAndPurge(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	e := mustOpen(t, Config{DataDir: dir, ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{ID: "../../outside", Scope: "中文/project #1"})
	file := transcriptPath(t, e, s.ID)
	if !strings.HasPrefix(file, filepath.Join(dir, "projects")+string(filepath.Separator)) {
		t.Fatal(file)
	}
	checkTranscript(t, file, 1)
	result, err := s.Chat(ctx, "transcript-secret\nquestion", Key("one"))
	if err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	checkTranscript(t, file, 3)
	history, err := s.Messages(ctx, Page{})
	if err != nil || len(history.Items) != 2 {
		t.Fatal(history, err)
	}
	first := history.Items[0]
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.EditMessage(ctx, s.ID, first.ID, "transcript-secret edited", Expect(1)); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.HasPrefix(after, before) {
		t.Fatal("history was overwritten", err)
	}
	checkTranscript(t, file, 4)
	assertIndexOnly(t, dir)
	stop := errors.New("rollback")
	if err = e.store.Update(ctx, func(tx Transaction) error {
		if err := tx.Delete("messages", s.ID); err != nil {
			return err
		}
		return stop
	}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(`{"partial":`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, Config{DataDir: dir, ModelID: "mock/demo"})
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	history, err = s.Messages(ctx, Page{})
	if err != nil || len(history.Items) != 2 || history.Items[0].Text != "transcript-secret edited" {
		t.Fatal(history, err)
	}
	if original, err := e.Runs().Result(ctx, result.RunID); err != nil || original.Text != result.Text {
		t.Fatal(original, err)
	}
	if _, err = s.Chat(ctx, "next"); err != nil {
		t.Fatal(err)
	}
	checkTranscript(t, file, 6)
	if _, err = e.Sessions().Delete(ctx, s.ID, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("retired JSONL still accessible", err)
	}
}

func TestJSONLImportSQLAndKeepOriginalRevision(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "quail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	st, err := OpenSQL(ctx, "sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	old := mustOpen(t, Config{Store: st, ModelID: "mock/demo"})
	s := mustCreate(t, old, SessionConfig{Scope: "migration"})
	res, err := s.Chat(ctx, "transcript-secret original", Key("migrate"))
	if err != nil {
		t.Fatal(err)
	}
	xs, err := s.Messages(ctx, Page{})
	if err != nil || len(xs.Items) != 2 {
		t.Fatal(xs, err)
	}
	if _, err = old.EditMessage(ctx, s.ID, xs.Items[0].ID, "transcript-secret new", Expect(1)); err != nil {
		t.Fatal(err)
	}
	run, err := old.Runs().Status(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	if err = st.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		e := mustOpen(t, Config{DataDir: dir, ModelID: "mock/demo"})
		a, err := e.Sessions().Get(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		history, err := a.Messages(ctx, Page{})
		if err != nil || len(history.Items) != 2 || history.Items[0].Text != "transcript-secret new" {
			t.Fatal(history, err)
		}
		task, err := e.Tasks().Get(ctx, run.TaskID)
		if err != nil || task.Goal != "transcript-secret original" {
			t.Fatal(task, err)
		}
		r, err := a.Chat(ctx, "transcript-secret original", Key("migrate"))
		if err != nil || r.RunID != run.ID || r.Text != res.Text {
			t.Fatal(r, err)
		}
		checkTranscript(t, transcriptPath(t, e, s.ID), 4)
		assertIndexOnly(t, dir)
		if err = e.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestJSONLIndexIndependentOfDamagedFile(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{DataDir: t.TempDir(), ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{Scope: "work"})
	if _, err := s.Chat(ctx, "example"); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(transcriptPath(t, e, s.ID), 1); err != nil {
		t.Fatal(err)
	}
	if page, err := e.Sessions().List(ctx, "work", Page{}); err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	if _, err := s.Messages(ctx, Page{}); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
}

func TestJSONLSnapshotSurvivesDelete(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := Config{DataDir: t.TempDir(), ModelID: "mock/demo"}
	e := mustOpen(t, cfg)
	peer := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	if _, err := s.Chat(ctx, "keep snapshot"); err != nil {
		t.Fatal(err)
	}
	path := transcriptPath(t, e, s.ID)
	if err := e.store.View(ctx, func(r Reader) error {
		if _, err := r.Get("sessions", s.ID); err != nil {
			return err
		}
		if _, err := peer.Sessions().Delete(ctx, s.ID, Expect(s.Version)); err != nil {
			return err
		}
		old, err := get[[]core.Message](r, "messages", s.ID)
		if err != nil || len(old) != 2 || old[0].Text != "keep snapshot" {
			t.Fatal(old, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, cfg)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
