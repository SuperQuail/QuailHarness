package workbench

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/startuptrace"
)

func TestWorkspaceIndexStartupCounters(t *testing.T) {
	ctx := t.Context()
	const child = "workspace-index-trace-child"
	if os.Args[len(os.Args)-1] == child {
		cfg := Config{DataDir: t.TempDir(), Engine: app.Config{ModelID: "mock/demo"}}
		m := manager(t, cfg)
		w := register(t, m, OpenInput{Root: t.TempDir()})
		_, err := engine(t, m, w).Sessions().Create(ctx, app.SessionConfig{ID: "idle"})
		check(t, err)
		check(t, m.Close())
		m = manager(t, cfg)
		startuptrace.Mark("catalog_ready")
		page, err := m.SessionPage(ctx, w.ID, app.Page{})
		if err != nil || len(page.Items) != 1 || page.Items[0].Verified {
			t.Fatal(page, err)
		}
		check(t, m.RecoverLocal(ctx, nil))
		startuptrace.Mark("sidebar_ready")
		return
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkspaceIndexStartupCounters$", "--", child)
	cmd.Env = append(os.Environ(), "QH_STARTUP_TRACE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("trace child: %v %s", err, out)
	}
	var before, after map[string]int64
	for line := range bytes.Lines(out) {
		if data, ok := bytes.CutPrefix(line, []byte("QH_STARTUP_TRACE ")); ok {
			var event struct {
				Event    string
				Counters map[string]int64
			}
			check(t, json.Unmarshal(data, &event))
			switch event.Event {
			case "catalog_ready":
				before = event.Counters
			case "sidebar_ready":
				after = event.Counters
			}
		}
	}
	if before["engine_open"] != 1 || before["db_open"] != 1 || before["migration"] != 1 || after["db_readonly_open"] <= before["db_readonly_open"] {
		t.Fatalf("missing setup or readonly counters: %s", out)
	}
	for _, name := range []string{"engine_open", "runner_new", "db_open", "migration", "git_command", "git_status"} {
		if after[name] != before[name] {
			t.Errorf("idle workspace increased %s: %d -> %d", name, before[name], after[name])
		}
	}
	t.Logf("idle read-only opens: %d", after["db_readonly_open"]-before["db_readonly_open"])
}

func TestWorkspaceIndexColdAndWarm(t *testing.T) {
	ctx := t.Context()
	cfg := Config{DataDir: t.TempDir(), Engine: app.Config{ModelID: "mock/demo"}}
	m := manager(t, cfg)
	w := register(t, m, OpenInput{Root: t.TempDir()})
	other := register(t, m, OpenInput{Root: t.TempDir()})
	if page, err := m.SessionPage(ctx, w.ID, app.Page{}); err != nil || len(page.Items) != 0 || page.Next != "" {
		t.Fatal(page, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "workspaces")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("new workspace created state on read", err)
	}
	if _, err := m.SessionSummary(ctx, w.ID, "missing"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	e := engine(t, m, w)
	for _, id := range []string{"a", "b", "c"} {
		_, err := e.Sessions().Create(ctx, app.SessionConfig{ID: id, Scope: "bot:" + id, Title: "title " + id})
		check(t, err)
	}
	row, err := m.SessionSummary(ctx, w.ID, "b")
	check(t, err)
	if !row.Verified || row.Scope != "bot:b" || row.Version == 0 || row.AccessMode != core.WorkspaceWrite || m.slots[w.ID].engine != e {
		t.Fatal(row)
	}
	// An overlapping summary must share the warm reader instead of opening
	// a second connection with an unverified projection.
	m.slots[w.ID].mu.RLock()
	warm, err := m.SessionPage(ctx, w.ID, app.Page{Limit: 1})
	m.slots[w.ID].mu.RUnlock()
	if err != nil || len(warm.Items) != 1 || !warm.Items[0].Verified {
		t.Fatal("overlapping warm reader lost verification", warm, err)
	}
	check(t, m.Close())
	m = manager(t, cfg)
	// Losing the checkout must not hide the local index or bypass the next
	// real Engine acquisition's root-identity check.
	check(t, os.Rename(w.Root, w.Root+"-moved"))
	t.Cleanup(func() { check(t, os.Rename(w.Root+"-moved", w.Root)) })
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			first, err := m.SessionPage(ctx, w.ID, app.Page{Limit: 2})
			if err != nil || len(first.Items) != 2 || first.Items[0].ID != "a" || first.Items[1].ID != "b" || first.Next == "" {
				t.Error(first, err)
				return
			}
			last, err := m.SessionPage(ctx, w.ID, app.Page{After: first.Next, Limit: 2})
			if err != nil || len(last.Items) != 1 || last.Items[0].ID != "c" || last.Next != "" {
				t.Error(last, err)
			}
		})
	}
	wg.Wait()
	cold, err := m.SessionSummary(ctx, w.ID, "b")
	check(t, err)
	if cold.Verified || cold.AccessMode != "" || cold.Scope != row.Scope || cold.Version != row.Version || cold.Title != row.Title {
		t.Fatal(cold)
	}
	if _, err := m.SessionSummary(ctx, other.ID, "b"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("crossed workspace boundary", err)
	}
	if _, err := m.Engine(ctx, w.ID); !errors.Is(err, core.ErrConflict) {
		t.Fatal("missing root accepted", err)
	}
	for _, s := range m.slots {
		if s.engine != nil || s.runner != nil {
			t.Fatal("cold read activated a workspace")
		}
	}
	check(t, m.Close())
	if _, err := m.SessionPage(ctx, w.ID, app.Page{}); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}

func TestWorkspaceIndexBoundaries(t *testing.T) {
	ctx := t.Context()
	m := manager(t, Config{DataDir: t.TempDir()})
	w := register(t, m, OpenInput{Root: t.TempDir()})
	for _, bad := range []string{"", ".", "..", "../other", `..\other`, "C:other", "a.", "x\x00y"} {
		if _, err := m.SessionPage(ctx, bad, app.Page{}); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("workspace id %q accepted: %v", bad, err)
		}
	}
	if _, err := m.SessionSummary(ctx, w.ID, ""); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := m.SessionPage(ctx, "not-registered", app.Page{}); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	dir, err := m.indexDir(w.ID)
	check(t, err)
	check(t, os.MkdirAll(dir, 0700))
	outside := filepath.Join(t.TempDir(), "other.db")
	check(t, os.WriteFile(outside, make([]byte, 4096), 0600))
	if err := os.Link(outside, filepath.Join(dir, "quail.db")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if _, err := m.SessionPage(ctx, w.ID, app.Page{}); !errors.Is(err, os.ErrPermission) {
		t.Fatal("hard link accepted", err)
	}
	if err := m.RecoverLocal(ctx, nil); !errors.Is(err, os.ErrPermission) || m.slots[w.ID].runner != nil {
		t.Fatal("followed linked database during recovery", err)
	}
}

func TestWorkspaceIndexLinkedDirectory(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	m := manager(t, Config{DataDir: filepath.Join(base, "private")})
	w := register(t, m, OpenInput{Root: t.TempDir()})
	outside := filepath.Join(base, "outside")
	check(t, os.Mkdir(outside, 0700))
	if err := os.Symlink(outside, filepath.Join(m.cfg.DataDir, "workspaces")); err != nil {
		if runtime.GOOS != "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		// A directory junction does not require Developer Mode on Windows.
		cmd := exec.CommandContext(ctx, "cmd.exe", "/d", "/c", "mklink", "/J", `private\workspaces`, "outside")
		cmd.Dir = base
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("junctions unavailable: %v %s", err, out)
		}
		t.Log("verified using Windows directory junction")
	}
	if _, err := m.SessionPage(ctx, w.ID, app.Page{}); !errors.Is(err, core.ErrDenied) {
		t.Fatal("followed private-state symlink", err)
	}
}
