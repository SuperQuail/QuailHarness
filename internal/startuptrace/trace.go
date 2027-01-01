// Package startuptrace records opt-in process milestones on stderr. It accepts
// only known names and integers, never request bodies, paths, URLs or errors.
package startuptrace

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

var process = newRecorder(os.Getenv("QH_STARTUP_TRACE"), os.Stderr)

type recorder struct {
	mu       sync.Mutex
	start    time.Time
	out      io.Writer
	seen     map[string]bool
	counters map[string]int64
}

func newRecorder(flag string, out io.Writer) *recorder {
	if flag != "1" {
		return nil
	}
	r := &recorder{start: time.Now(), out: out, seen: make(map[string]bool), counters: make(map[string]int64)}
	for _, name := range []string{"engine_open", "runner_new", "db_open", "db_readonly_open", "migration", "git_validate", "git_status", "git_command", "request"} {
		r.counters[name], r.counters[name+"_us"] = 0, 0
	}
	for _, name := range []string{"request_bytes", "response_bytes", "git_status_join", "recovery_errors"} {
		r.counters[name] = 0
	}
	return r
}

// Enabled reports the switch read at process startup.
func Enabled() bool { return process != nil }

func frontend(name string) bool {
	switch name {
	case "first_paint", "composer_ready", "sidebar_ready", "settings_ready", "bot_ready", "interactive":
		return true
	}
	return false
}

// MarkFrontend accepts only authenticated page milestones. Repeated events
// (for example after a reload) succeed without replacing the first sample.
func MarkFrontend(name string) bool {
	if !Enabled() || !frontend(name) {
		return false
	}
	Mark(name)
	return true
}

// Mark snapshots cumulative counters once per milestone. Elapsed time uses
// the monotonic clock. A closed or unavailable stderr must not stop startup.
func Mark(name string) {
	if !Enabled() {
		return
	}
	switch name {
	case "process_start", "native_ready", "catalog_ready", "http_ready", "window_created", "window_shown", "recovery_done", "shutdown":
	default:
		if !frontend(name) {
			return
		}
	}
	r := process
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen[name] {
		return
	}
	r.seen[name] = true
	elapsed := time.Since(r.start)
	if name == "process_start" {
		elapsed = 0
	}
	line, err := json.Marshal(struct {
		Event     string           `json:"event"`
		ElapsedMS float64          `json:"elapsed_ms"`
		Counters  map[string]int64 `json:"counters"`
	}{name, float64(elapsed.Microseconds()) / 1000, r.counters})
	if err == nil {
		_, _ = r.out.Write(append(append([]byte("QH_STARTUP_TRACE "), line...), '\n'))
	}
}

// Add accumulates a fixed metric. Times use microseconds, sizes use bytes.
func Add(name string, n int64) {
	if !Enabled() || n < 0 {
		return
	}
	r := process
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.counters[name]; ok {
		r.counters[name] += n
	}
}

// Start counts an operation on entry, including one still running when a
// milestone is reached. Defer the returned function to add its elapsed time.
func Start(name string) func() {
	if !Enabled() || strings.HasSuffix(name, "_us") {
		return func() {}
	}
	start := time.Now()
	Add(name, 1)
	return func() { Add(name+"_us", time.Since(start).Microseconds()) }
}
