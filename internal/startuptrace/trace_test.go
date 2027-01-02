package startuptrace

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func capture(t *testing.T, flag string) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := process
	process = newRecorder(flag, &out)
	t.Cleanup(func() { process = old })
	return &out
}

func TestDisabledByDefault(t *testing.T) {
	for _, flag := range []string{"", "0", "true", " 1"} {
		out := capture(t, flag)
		Start("engine_open")()
		Add("request_bytes", 12)
		Mark("process_start")
		if Enabled() || MarkFrontend("interactive") || out.Len() != 0 {
			t.Fatalf("unexpected trace for %q", flag)
		}
	}
}

func TestRecoveryErrorsIsOnlyACounter(t *testing.T) {
	out := capture(t, "1")
	Add("recovery_errors", 1)
	Add("recovery_errors", 2)
	Add("recovery_errors_us", 12)
	Add("recovery_errors/private", 1)
	Mark("recovery_errors")
	if MarkFrontend("recovery_errors") || out.Len() != 0 {
		t.Fatal("accepted a counter as a milestone")
	}
	Mark("recovery_done")
	var sample struct {
		Counters map[string]int64 `json:"counters"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out.String(), "QH_STARTUP_TRACE ")), &sample); err != nil {
		t.Fatal(err)
	}
	if sample.Counters["recovery_errors"] != 3 || strings.Contains(out.String(), "recovery_errors_us") || strings.Contains(out.String(), "private") {
		t.Fatalf("unexpected recovery counters %v", sample.Counters)
	}
}

func TestMilestonesAndSanitization(t *testing.T) {
	out := capture(t, "1")
	for _, name := range []string{"", "C:/private/user", "text\ninteractive", "?session=private", "request/private", "git_command_us_us"} {
		Add(name, 1)
		Start(name)()
		Mark(name)
		if MarkFrontend(name) {
			t.Fatalf("accepted unexpected name %q", name)
		}
	}
	if out.Len() != 0 {
		t.Fatal("arbitrary event name reached the trace")
	}
	for _, name := range []string{"process_start", "native_ready", "catalog_ready", "http_ready", "window_created", "window_shown", "recovery_done"} {
		if MarkFrontend(name) {
			t.Fatalf("accepted native milestone %q from frontend", name)
		}
		Mark(name)
	}
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			defer Start("git_command")()
			Add("request_bytes", 100)
			MarkFrontend("first_paint")
		})
	}
	group.Wait()
	for _, name := range []string{"first_paint", "composer_ready", "sidebar_ready", "settings_ready", "bot_ready", "interactive"} {
		if !MarkFrontend(name) || !MarkFrontend(name) {
			t.Fatalf("rejected %q", name)
		}
	}
	Mark("shutdown")
	if strings.Contains(out.String(), "private") {
		t.Fatal("unexpected value in trace")
	}
	seen := make(map[string]bool)
	var previous float64
	for line := range strings.Lines(out.String()) {
		payload, ok := strings.CutPrefix(line, "QH_STARTUP_TRACE ")
		var sample struct {
			Event     string           `json:"event"`
			ElapsedMS float64          `json:"elapsed_ms"`
			Counters  map[string]int64 `json:"counters"`
		}
		if !ok || json.Unmarshal([]byte(payload), &sample) != nil || seen[sample.Event] || sample.ElapsedMS < previous {
			t.Fatalf("invalid sample %q", line)
		}
		seen[sample.Event], previous = true, sample.ElapsedMS
		if sample.Event == "shutdown" && (sample.Counters["git_command"] != 32 || sample.Counters["request_bytes"] != 3200 || sample.Counters["git_status"] != 0) {
			t.Fatalf("wrong totals %v", sample.Counters)
		}
	}
	if len(seen) != 14 || !seen["shutdown"] {
		t.Fatalf("got %v", seen)
	}
}
