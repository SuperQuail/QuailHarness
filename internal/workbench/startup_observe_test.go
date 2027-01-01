package workbench

import (
	"bytes"
	"encoding/json"
	"expvar"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Serve owns a concrete Manager and constructs the SSH dialer internally.
// Compile one private copy of the test binary before timing. Count calls at
// the actual data boundaries, not from row counts or client-side estimates.
// The only substitution of behavior is a deny-only SSH double. An unmatched
// anchor stops the benchmark before a host can start, including after refactors.
func startupProbeBinary(tb testing.TB) string {
	tb.Helper()
	tmp := tb.TempDir()
	replace := map[string]string{}
	for _, site := range []struct{ path, anchor, name, statement string }{
		{"app/workbench/session_index.go", `return m.readIndex(ctx, id, "", page)`, "attempts", ""},
		{"app/session_index.go", `return page, nil`, "pages", `if sessionID == "" { %s.Add(1) }`},
		{"app/sessions.go", `func (s sessionsService) List(`, "lists", ""},
		{"app/timeline_page.go", `func (s *Session) DisplayTimelinePage(`, "history", ""},
		{"app/timeline.go", `func (s *Session) DisplayTimeline(`, "full", ""},
		{"app/transcript.go", `func (r sqlReader) displayText(`, "fallback", ""},
		{"internal/workbench/host.go", `func (h *host) targets(`, "targets", ""},
		{"internal/workbench/startup.go", `startuptrace.Mark("recovery_done")`, "recovery", ""},
		{"runner/ssh/client.go", `c, err := dial(ctx, cfg, func() (io.ReadWriteCloser, error) { return start(cfg.Host) })`, "dials", `%s.Add(1); var c *Client; err := core.ErrDenied`},
	} {
		source, err := filepath.Abs(filepath.Join("../..", site.path))
		startupCheck(tb, err)
		data, err := os.ReadFile(source)
		startupCheck(tb, err)
		anchor := []byte(site.anchor)
		if bytes.Count(data, anchor) != 1 {
			tb.Fatalf("recheck %s observer in %s", site.name, site.path)
		}
		// Both pagination paths keep their original statements. Observe at
		// the entry of a function or before a single statement.
		name := "startupProbe_" + site.name
		statement := name + ".Add(1)"
		if site.statement != "" {
			statement = fmt.Sprintf(site.statement, name)
		}
		start := bytes.Index(data, anchor)
		if bytes.HasPrefix(anchor, []byte("func ")) {
			_, line, _ := bytes.Cut(data[start:], []byte("\n"))
			first := len(data) - len(line)
			if !bytes.HasSuffix(bytes.TrimSpace(data[start:first]), []byte("{")) {
				tb.Fatalf("unexpected declaration for %s", site.name)
			}
			start = first
		}
		end := start
		if site.name == "dials" {
			end += len(anchor)
		}
		modified := fmt.Sprintf("%s%s\n%s\nvar %s = startupProbeVars.NewInt(%q)\n", data[:start], statement, data[end:], name, name)
		withImport := bytes.Replace([]byte(modified), []byte("import ("), []byte("import (\nstartupProbeVars \"expvar\""), 1)
		file := filepath.Join(tmp, site.name+".go")
		startupCheck(tb, os.WriteFile(file, withImport, 0600))
		replace[source] = file
	}
	manifest := filepath.Join(tmp, "probe.json")
	body, err := json.Marshal(map[string]any{"Replace": replace})
	startupCheck(tb, err)
	startupCheck(tb, os.WriteFile(manifest, body, 0600))
	exe := filepath.Join(tmp, "startup.test.exe")
	cmd := exec.CommandContext(tb.Context(), "go", "test", "-c", "-mod=readonly", "-overlay", manifest, "-o", exe, ".")
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=", "GOPROXY=off", "GOSUMDB=off", "GOVCS=*:off")
	if out, err := cmd.CombinedOutput(); err != nil {
		tb.Fatalf("compile offline probe: %v\n%s", err, out)
	}
	return exe
}

// expvar.Int is process-local and atomic. Every measured child starts at zero.
func startupCount(t *testing.T, name string) int64 {
	t.Helper()
	value, ok := expvar.Get("startupProbe_" + name).(*expvar.Int)
	if !ok {
		t.Fatalf("missing startup observer %s", name)
	}
	return value.Value()
}
