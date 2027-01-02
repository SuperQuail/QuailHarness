package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/startuptrace"
)

func TestHostStartupGates(t *testing.T) {
	h, _ := probeHost(t, false)
	h.boot = newHostStartup()
	h.window = func(action, section string) error { return nil }
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, q := range []request{{Op: "bootstrap"}, {Op: "window", Action: "main.minimize"}} {
		if _, err := h.call(ctx, q, nil); err != nil {
			t.Fatal("waiting for unrelated services", q.Op, err)
		}
	}
	// A settings write, workspace activation and Bot request must all stop
	// at their own readiness boundary, before reaching a store or engine.
	for _, q := range []request{{Op: "settingsGet"}, {Op: "settingsSave"}, {Op: "messages"}, {Op: "create"}, {Op: "botSnapshot"}, {Op: "botStream"}} {
		short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
		_, err := h.call(short, q, nil)
		stop()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("operation crossed a pending startup gate", q.Op, err)
		}
	}
	h.boot.settings.finish(nil)
	if _, err := h.call(ctx, request{Op: "settingsGet"}, nil); err != nil {
		t.Fatal("settings waited for Bot", err)
	}
	h.boot.bot.finish(errBotStartup)
	if _, err := h.call(ctx, request{Op: "botSnapshot"}, nil); !errors.Is(err, errBotStartup) {
		t.Fatal("Bot startup error lost", err)
	}
	if _, err := h.call(ctx, request{Op: "settingsGet"}, nil); err != nil {
		t.Fatal("Bot failure poisoned settings", err)
	}
}

func TestServeStartupFailureIsolation(t *testing.T) {
	t.Setenv("QH_API_KEY", "")
	for _, fail := range []string{"settings", "bot", "launch"} {
		t.Run(fail, func(t *testing.T) {
			dir := t.TempDir()
			if fail != "launch" {
				for _, file := range []string{"workbench.lock", fail} {
					if err := os.WriteFile(filepath.Join(dir, file), []byte("fixture"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			assets := fstest.MapFS{
				"index.html": {Data: []byte(`<html lang="zh-CN"></html>`)},
				"app.js":     {Data: []byte("js")},
				"app.css":    {Data: []byte("css")},
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			launched := false
			err := Serve(ctx, Options{DataDir: dir, Demo: true, Assets: assets}, func(link string) error {
				launched = true
				if fail == "launch" {
					return errors.New("private launch error")
				}
				u, err := url.Parse(link)
				if err != nil {
					t.Fatal("invalid local launch address")
				}
				post := func(op string) int {
					t.Helper()
					body, _ := json.Marshal(object{"op": op})
					r, err := http.NewRequestWithContext(ctx, "POST", "http://"+u.Host+"/api/workbench", bytes.NewReader(body))
					if err != nil {
						t.Fatal("request construction failed")
					}
					authorize(r, u.Host, strings.TrimPrefix(u.Fragment, "workbench/"))
					res, err := http.DefaultClient.Do(r)
					if err != nil {
						t.Fatal("request blocked during launch", op)
					}
					defer res.Body.Close()
					data, err := io.ReadAll(res.Body)
					if err != nil || bytes.Contains(data, []byte(filepath.Base(dir))) && res.StatusCode >= 400 {
						t.Fatal("failed to read reply or leaked a private directory", op)
					}
					return res.StatusCode
				}
				if post("bootstrap") != 200 || (post("settingsGet") == 200) != (fail == "bot") || post("botSnapshot") < 400 || post("bootstrap") != 200 {
					t.Fatal("startup failures were not isolated")
				}
				cancel()
				return nil
			})
			if !launched || (err != nil) != (fail == "launch") || err != nil && strings.Contains(err.Error(), "private") {
				t.Fatal("launch did not run exactly as expected", err)
			}
			// The failed initializer must be joined before Serve returns.
			m, err := catalog.Open(t.Context(), catalog.Config{DataDir: dir})
			if err != nil {
				t.Fatal("catalog lock leaked after shutdown", err)
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Run in a clean process because startuptrace reads the opt-in flag once and
// records each milestone only once for the lifetime of the host.
func TestRecoveryProbeFailureTrace(t *testing.T) {
	if os.Getenv("QH_RECOVERY_TRACE_TEST") != "1" {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRecoveryProbeFailureTrace$")
		cmd.Env = []string{"QH_STARTUP_TRACE=1", "QH_RECOVERY_TRACE_TEST=1"}
		for _, key := range []string{"SystemRoot", "TMP", "TEMP", "TMPDIR"} {
			if value, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated recovery test failed: %v, %s", err, output)
		}
		for line := range strings.Lines(string(output)) {
			if data, ok := strings.CutPrefix(line, "QH_STARTUP_TRACE "); ok {
				var sample struct {
					Event    string
					Counters map[string]int64
				}
				if json.Unmarshal([]byte(data), &sample) == nil && sample.Event == "recovery_done" {
					if sample.Counters["recovery_errors"] != 1 || sample.Counters["engine_open"] != 0 {
						t.Fatal("wrong isolated failure count", sample.Counters)
					}
					return
				}
			}
		}
		t.Fatal("missing recovery trace")
	}
	ctx := t.Context()
	dir := t.TempDir()
	m, err := catalog.Open(ctx, catalog.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	broken, err := m.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	idle, err := m.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(dir, "workspaces", broken.ID, "engine")
	if err := os.MkdirAll(engine, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(engine, "quail.db"), []byte("corrupt SQLite fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	h := &host{manager: m, boot: newHostStartup(), life: ctx}
	h.recoverLocal()
	if _, ok := h.boot.recovered.Load(broken.ID); ok || h.revision.Load() != 0 {
		t.Fatal("broken workspace reported as restored")
	}
	if page, err := h.workspaceSessions(ctx, request{WorkspaceID: broken.ID}); err == nil || page != nil {
		t.Fatal("corrupt database reported as empty")
	}
	if page, err := h.workspaceSessions(ctx, request{WorkspaceID: idle.ID}); err != nil || len(page["sessions"].([]object)) != 0 {
		t.Fatal("failed probe poisoned idle workspace", err)
	}
	if page, err := h.searchSessions(ctx, request{}); err != nil || page["partial"] != true {
		t.Fatal("failed probe lost from global search", err)
	}
}

type streamRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (r *streamRecorder) SetWriteDeadline(t time.Time) error {
	r.deadlines = append(r.deadlines, t)
	return nil
}

func TestStartupTraceAllowlistAndStream(t *testing.T) {
	h := &host{boot: newHostStartup()}
	for _, name := range []string{"", "catalog_ready", "first_paint/secret", "http://localhost/private", "C:/private"} {
		if _, err := h.call(t.Context(), request{Op: "startupMark", Name: name}, nil); !errors.Is(err, core.ErrInvalid) {
			t.Fatal("untrusted milestone accepted")
		}
	}
	if _, err := h.call(t.Context(), request{Op: "startupMark", Name: "interactive"}, nil); (err == nil) != startuptrace.Enabled() {
		t.Fatal("trace switch not respected", err)
	}
	p := &endpoint{host: "127.0.0.1:4201", token: "probe", call: func(_ context.Context, _ request, emit func(object) error) (object, error) {
		return nil, emit(object{"event": 1})
	}}
	r := httptest.NewRequest("POST", "/api/workbench", strings.NewReader(`{"op":"watch","workspaceID":"w","sessionID":"s","runID":"r","after":0}`))
	authorize(r, p.host, p.token)
	w := &streamRecorder{ResponseRecorder: httptest.NewRecorder()}
	p.ServeHTTP(w, r)
	if !w.Flushed || w.Header().Get("Content-Type") != "application/x-ndjson" || len(w.deadlines) != 2 || w.deadlines[0].IsZero() || !w.deadlines[1].IsZero() || w.Body.String() != "{\"event\":1}\n" {
		t.Fatal("NDJSON flush or deadline lost")
	}
}
