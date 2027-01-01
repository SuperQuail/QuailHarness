package app

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func inspectDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "quail.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func scalar(t *testing.T, db *sql.DB, q string, params ...any) int {
	t.Helper()
	var count int
	if err := db.QueryRowContext(t.Context(), q, params...).Scan(&count); err != nil {
		t.Fatal(q, err)
	}
	return count
}

func verifyDatabase(t *testing.T, db *sql.DB) {
	t.Helper()
	if got := scalar(t, db, "SELECT COUNT(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'"); got != 6 {
		t.Fatalf("got %d tables, want 6", got)
	}
	var integrity string
	if err := db.QueryRowContext(t.Context(), "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity: %q, %v", integrity, err)
	}
}

func TestRelationalRunAndFork(t *testing.T) {
	ctx := integrationContext(t)
	cfg := Config{DataDir: t.TempDir(), ModelID: "mock/demo", Toolset: toolset.Of(toolset.Delegation)}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "acctA", Delegates: []Delegate{{When: "verify", Name: "audit", Toolset: toolset.None()}}})
	res, err := s.Chat(ctx, "hello", DelegateTo("audit", "check"), Key("hello-1"))
	if err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	if err = e.Events().Ack(ctx, res.RunID, 1); err != nil {
		t.Fatal(err)
	}
	run, err := e.Runs().Status(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := e.Publish(ctx, run.TaskID, "proof.txt", []byte("proof"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.Messages(ctx, Page{})
	if err != nil || len(history.Items) != 2 {
		t.Fatal(history, err)
	}
	branch, err := s.Fork(ctx, history.Items[0].ForkPoint, Key("branch"))
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	for _, tbl := range strings.Fields("quail_sessions quail_messages quail_runs quail_events quail_usage_records quail_records") {
		if scalar(t, db, "SELECT COUNT(*) FROM "+tbl) == 0 {
			t.Errorf("empty %s", tbl)
		}
	}
	if got := scalar(t, db, "SELECT count(*) FROM quail_runs r JOIN quail_messages m ON m.session_id=r.session_id WHERE r.request_key=?", "hello-1"); got != 2 {
		t.Fatalf("run messages: %d", got)
	}
	// Scalar columns are authoritative over runtime_state JSON.
	if _, err = db.ExecContext(ctx, "UPDATE quail_sessions SET title=? WHERE id=?", "manual title", branch.ID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	e = mustOpen(t, cfg)
	branch, err = e.Sessions().Get(ctx, branch.ID)
	if err != nil || branch.Title != "manual title" {
		t.Fatal(branch, err)
	}
	if _, err = e.Sessions().Delete(ctx, s.ID, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	xs, err := branch.Messages(ctx, Page{})
	if err != nil || len(xs.Items) != 1 || xs.Items[0].Text != "hello" {
		t.Fatal(xs, err)
	}
	if _, err = e.Artifacts().Read(ctx, artifact.Ref); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = e.Runs().ByKey(ctx, "hello-1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = e.Sessions().Delete(ctx, branch.ID, Expect(branch.Version)); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db = inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	for _, table := range strings.Fields("quail_sessions quail_messages quail_runs quail_events quail_usage_records") {
		if scalar(t, db, "SELECT COUNT(*) FROM "+table) != 0 {
			t.Errorf("retained %s", table)
		}
	}
}

func TestSQLiteReplayAndArtifactAfterRestart(t *testing.T) {
	ctx := integrationContext(t)
	cfg := Config{DataDir: t.TempDir(), ModelID: "mock/demo"}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	a, err := s.Chat(ctx, "hello", Key("same"))
	if err != nil || a.State != "Succeeded" {
		t.Fatal(a, err)
	}
	r, err := e.Runs().Status(ctx, a.RunID)
	if err != nil {
		t.Fatal(err)
	}
	art, err := e.Publish(ctx, r.TaskID, "log.txt", []byte("real bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}

	e = mustOpen(t, cfg)
	s, err = e.Session(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.Chat(ctx, "hello", Key("same"))
	if err != nil || result.RunID != a.RunID || result.Text != a.Text {
		t.Fatal(result, err)
	}
	data, err := e.Artifacts().Read(ctx, art.Ref)
	if err != nil || string(data) != "real bytes" {
		t.Fatal(err, string(data))
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	db := inspectDB(t, cfg.DataDir)
	verifyDatabase(t, db)
	if scalar(t, db, "SELECT COUNT(*) FROM quail_usage_records") != 1 {
		t.Fatal("unexpected bill count")
	}
}

func TestOpenSQLAndBugFixes(t *testing.T) {
	ctx := integrationContext(t)
	t.Run("OpenSQL external DB", func(t *testing.T) {
		rawDB, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer rawDB.Close()
		rawDB.SetMaxOpenConns(1)
		st, err := OpenSQL(ctx, "sqlite", rawDB)
		if err != nil {
			t.Fatal(err)
		}
		e, err := New(core.ModelFunc(func(_ context.Context, _ core.Request) (core.Reply, error) { return core.Reply{Text: "ok"}, nil }), WithStore(st))
		if err != nil {
			t.Fatal(err)
		}
		s := mustCreate(t, e, SessionConfig{Title: "via OpenSQL"})
		if res, err := s.Chat(ctx, "hi"); err != nil || res.Text != "ok" {
			t.Fatal(res, err)
		}
		// Unkeyed mutations must not bloat the requests table.
		if n := scalar(t, rawDB, "SELECT COUNT(*) FROM quail_records WHERE bucket='requests'"); n != 0 {
			t.Fatalf("unkeyed mutations polluted requests: %d", n)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		if err := rawDB.PingContext(ctx); err != nil {
			t.Fatalf("caller db closed: %v", err)
		}
	})

	t.Run("Session SendParts syncs version after Expect", func(t *testing.T) {
		e := mustOpen(t, Config{ModelID: "mock/demo"})
		s := mustCreate(t, e, SessionConfig{})
		if res, err := s.Chat(ctx, "first"); err != nil || res.State != "Succeeded" {
			t.Fatal(res, err)
		}
		if _, err := e.Context().Compact(ctx, s.ID, Expect(s.Version)); err != nil {
			t.Fatal(err)
		}
		// DB version is now s.Version+1; passing explicit Expect must resync handle version.
		if res, err := s.Chat(ctx, "second", Expect(s.Version+1)); err != nil || res.State != "Succeeded" {
			t.Fatal(res, err)
		}
		if res, err := s.Chat(ctx, "third"); err != nil || res.State != "Succeeded" {
			t.Fatal("stale handle version after Expect:", res, err)
		}
	})

	t.Run("Authorizer called once per allowed tool call", func(t *testing.T) {
		var authCalls atomic.Int32
		reg := core.NewToolRegistry()
		if err := reg.Register(echoToolForTest(), echoHandlerForTest); err != nil {
			t.Fatal(err)
		}
		e, task := hostToolTask(t, Config{
			Tools: reg,
			Policy: core.AuthorizeFunc(func(_ context.Context, _ core.ToolContext) (core.Decision, error) {
				authCalls.Add(1)
				return core.Decision{Verdict: "allow"}, nil
			}),
		})
		res, err := e.Tools().Call(ctx, task, core.ToolCall{Tool: core.ToolRef{Name: "echo", Version: "1"}, Args: raw(map[string]string{"text": "hi"})})
		if err != nil || res.State != "Succeeded" || authCalls.Load() != 1 {
			t.Fatalf("res=%+v err=%v authCalls=%d", res, err, authCalls.Load())
		}
	})

	t.Run("Thinking blocks and OpenAI SSE heartbeat", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/messages"):
				io.WriteString(w, `{"type":"message","id":"m1","role":"assistant","content":[{"type":"thinking","text":"secret"},{"type":"text","text":"visible"}],"stop_reason":"end_turn"}`)
			case strings.Contains(r.URL.Path, ":generateContent"):
				io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"secret","thought":true,"thoughtSignature":"sig"},{"text":"visible"}]},"finishReason":"STOP"}]}`)
			default:
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[]}\n\n")
				io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"visible\"},\"finish_reason\":\"stop\"}]}\n\n")
				io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{}}]}\n\n")
				io.WriteString(w, "data: [DONE]")
			}
		}))
		defer srv.Close()
		for _, proto := range []string{"anthropic", "gemini", "openai"} {
			m, err := core.NewModel(core.ModelConfig{Protocol: proto, RemoteID: "test", Endpoint: srv.URL, HTTPClient: srv.Client()})
			if err != nil {
				t.Fatal(proto, err)
			}
			var rep core.Reply
			if proto == "openai" {
				rep, err = m.Stream(ctx, core.Request{Messages: []core.Message{{Role: "user", Text: "hi"}}}, func(core.Delta) error { return nil })
			} else {
				rep, err = m.Chat(ctx, "hi")
			}
			if err != nil || rep.Text != "visible" {
				t.Fatalf("%s: rep=%+v err=%v", proto, rep, err)
			}
		}
	})
}
