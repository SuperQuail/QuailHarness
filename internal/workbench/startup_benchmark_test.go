package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

// Run with -run '^$' -bench '^BenchmarkWorkbenchStartup$' -benchtime=20x.
// For the historical e7e18bf comparison, set QH_BENCH_E7E18BF=1.
// A failed API call never triggers a fallback.
// A cold sample is a new test process, Serve and authenticated loopback reads.
// The OS page cache is not flushed. Assets are stubs, no browser is launched.
// A hot sample repeats the same reads on that host, before opening a session.
type startupCase struct {
	Workspaces, Sessions, Messages      int
	List, Git, Broken, Remote, Baseline bool
	EnabledSSH, AllMessages             bool
	WorkspaceID, Recovery, RecordID     string
	Started                             time.Time
}

func BenchmarkWorkbenchStartup(b *testing.B) {
	legacy := os.Getenv("QH_BENCH_E7E18BF") == "1"
	exe, err := os.Executable()
	startupCheck(b, err)
	if !legacy {
		exe = startupProbeBinary(b)
	}
	// Both SSH modes reopen exactly the same registered, disconnected node.
	// Keep its directory alive until both sub-benchmarks have finished.
	var sshRoot, sshID string
	run := func(name string, s startupCase) {
		s.Baseline = legacy
		b.Run(name, func(sample *testing.B) {
			if s.Remote {
				if sshRoot == "" {
					sshRoot = b.TempDir()
					s.prepare(sample, sshRoot, nil)
					sshID = s.WorkspaceID
				}
				s.WorkspaceID = sshID
				s.run(sample, exe, sshRoot)
				return
			}
			s.run(sample, exe, "")
		})
	}
	for _, n := range []int{0, 1, 10, 50, 100} {
		run(fmt.Sprintf("idle/%d", n), startupCase{Workspaces: n})
	}
	for _, n := range []int{0, 20, 500, 5000, 10000} {
		run(fmt.Sprintf("sessions/%d", n), startupCase{Workspaces: 1, Sessions: n, List: true})
	}
	run("messages/10000", startupCase{Workspaces: 1, Sessions: 1, Messages: 10000})
	run("git", startupCase{Workspaces: 1, Git: true})
	run("broken", startupCase{Workspaces: 2, Broken: true})
	run("offlineSSH", startupCase{Workspaces: 1, Remote: true})
	if !legacy {
		run("enabledIdleSSH", startupCase{Workspaces: 1, Remote: true, EnabledSSH: true})
	}
	for _, kind := range []string{"approvals", "jobs"} {
		run("recover/"+kind, startupCase{Workspaces: 1, Sessions: 1, Recovery: kind})
	}
}

func startupCheck(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

// Only use synthetic home directories and a local, non-interactive Git.
func startupEnv(root string) []string {
	var env []string
	for _, key := range []string{"PATH", "SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT"} {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "TMPDIR", "TMP", "TEMP"} {
		env = append(env, key+"="+root)
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0")
}

// Registration only. Neither SSH sample establishes a connection.
type startupRemote struct{ core.Runner }

func (startupRemote) Root() string                    { return "/offline" }
func (startupRemote) Identity() string                { return "offline" }
func (startupRemote) RepositoryID() string            { return "" }
func (startupRemote) Close() error                    { return nil }
func (startupRemote) Reconnect(context.Context) error { return core.ErrDenied }

func (s *startupCase) prepare(b testing.TB, root string, recovery func(root, dir string)) {
	ctx := b.Context()
	data := filepath.Join(root, "data")
	m, err := catalog.Open(ctx, catalog.Config{DataDir: data, Engine: app.Config{Model: offline{}, Mode: core.ReadOnly},
		Remote: func(context.Context, catalog.Workspace) (catalog.Remote, error) { return startupRemote{}, nil }})
	startupCheck(b, err)
	defer func() { startupCheck(b, m.Close()) }()
	for i := range s.Workspaces {
		in := catalog.OpenInput{Root: filepath.Join(root, fmt.Sprintf("workspace%d", i))}
		if s.Remote {
			in.Root, in.Host = "/offline", "offline"
		} else {
			startupCheck(b, os.Mkdir(in.Root, 0700))
		}
		if s.Git {
			if _, err := exec.LookPath("git"); err != nil {
				b.Skip("git unavailable")
			}
			cmd := exec.CommandContext(ctx, "git", "init", "--quiet", "--template=")
			cmd.Dir, cmd.Env = in.Root, startupEnv(root)
			startupCheck(b, cmd.Run())
			startupCheck(b, os.WriteFile(filepath.Join(in.Root, "note"), []byte("untracked"), 0600))
		}
		w, err := m.OpenWorkspace(ctx, in)
		startupCheck(b, err)
		s.WorkspaceID = w.ID
		if s.Remote {
			continue
		}
		dir := filepath.Join(data, "workspaces", w.ID, "engine")
		if recovery != nil {
			recovery(w.Root, dir)
			continue
		}
		if s.Broken && i == 1 {
			startupCheck(b, os.MkdirAll(dir, 0700))
			startupCheck(b, os.WriteFile(filepath.Join(dir, "quail.db"), []byte("not a database"), 0600))
			continue
		}
		// Prepare actual per-workspace SQLite stores; do not time migrations,
		// registration, session creation or the synthetic transcript append.
		e, err := m.Engine(ctx, w.ID)
		startupCheck(b, err)
		for j := range s.Sessions {
			id := fmt.Sprintf("s%05d", j)
			_, err := e.Sessions().Create(ctx, app.SessionConfig{ID: id, Scope: w.ID, Title: "会话 " + id})
			startupCheck(b, err)
		}
		if s.Messages > 0 {
			store, err := app.OpenSQLite(ctx, dir)
			startupCheck(b, err)
			defer func() { startupCheck(b, store.(io.Closer).Close()) }()
			ms := make([]core.Message, s.Messages)
			for j := range ms {
				ms[j] = core.Message{ID: fmt.Sprintf("m%d", j), RunID: fmt.Sprintf("r%d", j/2), Seq: int64(j + 1), Role: []string{"user", "assistant"}[j%2], Text: fmt.Sprintf("line %d", j)}
			}
			body, err := json.Marshal(ms)
			startupCheck(b, err)
			startupCheck(b, store.Update(ctx, func(tx app.Transaction) error { return tx.Put("messages", "s00000", body) }))
		}
	}
}

func (s startupCase) run(b *testing.B, exe, root string) {
	if s.Recovery == "" && root == "" {
		root = b.TempDir()
		s.prepare(b, root, nil)
	}
	samples := map[string][]float64{}
	for b.Loop() {
		if s.Recovery != "" {
			// Recovery mutates its input. Reusing it would measure an idle restart.
			b.StopTimer()
			root = b.TempDir()
			s.prepare(b, root, func(root, dir string) { s.seedRecovery(b, root, dir) })
			b.StartTimer()
		}
		for name, value := range s.probe(b, exe, root) {
			samples[name] = append(samples[name], value)
		}
	}
	// Suppress the framework's process shutdown and validation-inclusive ns/op.
	b.ReportMetric(0, "ns/op")
	for name, values := range samples {
		if len(values) != b.N {
			b.Fatalf("incomplete %s samples", name)
		}
		if strings.HasPrefix(name, "count/") {
			for _, v := range values {
				if v != values[0] {
					b.Fatalf("inconsistent %s: %v", name, values)
				}
			}
			b.ReportMetric(values[0], strings.TrimPrefix(name, "count/"))
			continue
		}
		if name == "cold" {
			b.ReportMetric(values[0], "first-ms")
		}
		slices.Sort(values)
		for _, p := range []int{50, 95} {
			b.ReportMetric(values[(p*b.N+99)/100-1], fmt.Sprintf("%s-p%d-ms", name, p))
		}
	}
}

func (s startupCase) probe(tb testing.TB, exe, root string) map[string]float64 {
	tb.Helper()
	cmd := exec.CommandContext(tb.Context(), exe, "-test.run=^TestWorkbenchStartupProbe$", "-test.timeout=2m")
	cmd.Dir, cmd.Env = root, append(startupEnv(root), "QH_STARTUP_PROBE=1")
	s.Started = time.Now()
	data, err := json.Marshal(s)
	startupCheck(tb, err)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	if err != nil {
		tb.Fatalf("startup probe: %v\n%s", err, out)
	}
	var sample map[string]float64
	startupCheck(tb, json.NewDecoder(bytes.NewReader(out)).Decode(&sample))
	return sample
}

// TestWorkbenchStartupProbe is the re-exec entry point. Never read a caller's
// data directory or credentials. The parent supplies a temporary working dir.
func TestWorkbenchStartupProbe(t *testing.T) {
	if os.Getenv("QH_STARTUP_PROBE") != "1" {
		t.Skip("benchmark subprocess only")
	}
	var s startupCase
	startupCheck(t, json.NewDecoder(os.Stdin).Decode(&s))
	data, err := filepath.Abs("data")
	startupCheck(t, err)
	assets := fstest.MapFS{}
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		assets[name] = &fstest.MapFile{Data: []byte(name)}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	ready, done := make(chan string, 1), make(chan error, 1)
	observed := !s.Baseline && !s.AllMessages
	if observed || s.EnabledSSH {
		// Never allow the SSH case in an ordinary, uninstrumented binary.
		if startupCount(t, "dials") != 0 || s.EnabledSSH && (!observed || !s.Remote) {
			t.Fatal("invalid offline SSH probe")
		}
	}
	o := Options{Assets: assets, DataDir: data, Demo: true, DisableModelsDev: true, SSH: s.EnabledSSH}
	metrics := map[string]float64{}
	ms := func(start time.Time) float64 { return float64(time.Since(start)) / float64(time.Millisecond) }
	start := time.Now()
	go func() { done <- Serve(ctx, o, func(link string) error { ready <- link; return nil }) }()
	var link string
	select {
	case link = <-ready:
	case err := <-done:
		t.Fatal("Serve exited before launch", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	metrics["serve"] = ms(start)
	shutdown := sync.OnceFunc(func() { cancel(); startupCheck(t, <-done) })
	defer shutdown()
	u, err := url.Parse(link)
	if err != nil || u.Hostname() != "127.0.0.1" || !strings.HasPrefix(u.Fragment, "workbench/") {
		t.Fatal("invalid loopback address")
	}
	client := &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	var requests atomic.Int64
	call := func(op, before string) ([]byte, error) {
		q := object{"op": op}
		if op == "workspaceSessions" {
			q["workspaceID"], q["before"], q["limit"] = s.WorkspaceID, before, 50
		}
		if op == "botSnapshot" {
			q["limit"] = 50
		}
		if op == "messages" {
			q["workspaceID"], q["sessionID"] = s.WorkspaceID, "s00000"
			if before != "" {
				q["before"] = before
			}
		}
		body, err := json.Marshal(q)
		if err != nil {
			return nil, err
		}
		r, err := http.NewRequestWithContext(ctx, "POST", "http://"+u.Host+"/api/workbench", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		authorize(r, u.Host, strings.TrimPrefix(u.Fragment, "workbench/"))
		requests.Add(1)
		res, err := client.Do(r)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if s.Broken && op == "workspaceSessions" {
			if res.StatusCode < 400 {
				return nil, fmt.Errorf("broken database returned a successful list")
			}
			return nil, nil
		}
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: HTTP %d", op, res.StatusCode)
		}
		return io.ReadAll(res.Body)
	}
	// Requests, attempted SessionPage calls and successfully returned index
	// pages are distinct, especially when the on-disk index is corrupt.
	var lastRequests, lastPages, lastAttempts int64
	checkpoint := func(name string, wantRequests, wantAttempts, wantPages int64) {
		if !observed {
			return
		}
		n, attempts, pages := requests.Load(), startupCount(t, "attempts"), startupCount(t, "pages")
		r, a, p := n-lastRequests, attempts-lastAttempts, pages-lastPages
		if r != wantRequests || a != wantAttempts || p != wantPages {
			t.Fatalf("%s: requests/attempts/pages %d/%d/%d, want %d/%d/%d", name, r, a, p, wantRequests, wantAttempts, wantPages)
		}
		metrics["count/"+name+"-requests"] = float64(r)
		metrics["count/"+name+"-pages"] = float64(p)
		if a != 0 {
			metrics["count/"+name+"-attempts"] = float64(a)
		}
		lastRequests, lastAttempts, lastPages = n, attempts, pages
		if startupCount(t, "dials") != 0 || startupCount(t, "lists") != 0 || startupCount(t, "history") != 0 {
			t.Fatalf("%s: premature dial, session scan or history read", name)
		}
	}
	// Compare the same visible home content even though the request graph
	// changes. Finish all body reads before checking the decoded responses.
	type result struct {
		op   string
		body []byte
		err  error
	}
	catalogOp, other := "bootstrap", []string{"settingsGet", "botSnapshot"}
	if s.Baseline {
		catalogOp, other = "state", []string{"settingsGet"}
	}
	for _, phase := range []string{"api", "hot"} {
		started := time.Now()
		results := make(chan result, len(other))
		for _, op := range other {
			go func() {
				body, err := call(op, "")
				results <- result{op, body, err}
			}()
		}
		body, err := call(catalogOp, "")
		stateMS := ms(started)
		startupCheck(t, err)
		var settingsBody []byte
		botBody := body
		for range other {
			r := <-results
			startupCheck(t, r.err)
			if r.op == "settingsGet" {
				settingsBody = r.body
			} else {
				botBody = r.body
			}
		}
		metrics[phase] = ms(started)
		if phase == "api" {
			metrics["cold"] = ms(s.Started)
			if s.List && s.Baseline {
				metrics["list"] = stateMS
			}
		}
		s.checkHome(t, body, settingsBody, botBody)
		if phase == "api" {
			checkpoint("cold", 3, 0, 0)
		} else {
			checkpoint("hot", 3, 0, 0)
		}
	}
	if s.EnabledSSH {
		// Do not charge the recovery barrier or the user's search to startup.
		for startupCount(t, "recovery") == 0 {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
		checkpoint("recovery", 0, 0, 0)
		body, err := call("searchSessions", "")
		startupCheck(t, err)
		var search struct {
			Sessions []json.RawMessage
			Partial  bool
			Next     string
		}
		startupCheck(t, json.Unmarshal(body, &search))
		if search.Partial || search.Sessions == nil || len(search.Sessions) != 0 || search.Next != "" {
			t.Fatal("invalid offline search")
		}
		checkpoint("search", 1, 1, 1)
	}
	if !s.Baseline && (s.List || s.Broken) {
		before := ""
		for offset := 0; offset < 100; offset += 50 {
			started := time.Now()
			body, err := call("workspaceSessions", before)
			elapsed := ms(started)
			startupCheck(t, err)
			if offset == 0 {
				metrics["list"] = elapsed
				if s.Broken {
					checkpoint("list", 1, 1, 0)
					break
				}
				checkpoint("list", 1, 1, 1)
			} else {
				metrics["more"] = elapsed
				checkpoint("more", 1, 1, 1)
			}
			var page struct {
				Sessions []struct {
					ID, WorkspaceID, Permission string
					Verified                    bool
				}
				Next string
			}
			startupCheck(t, json.Unmarshal(body, &page))
			if page.Sessions == nil || len(page.Sessions) != min(50, s.Sessions-offset) || (page.Next != "") != (s.Sessions > offset+50) {
				t.Fatal("invalid session page")
			}
			for i, row := range page.Sessions {
				if row.ID != fmt.Sprintf("s%05d", offset+i) || row.WorkspaceID != s.WorkspaceID || row.Verified || row.Permission != "" {
					t.Fatal("wrong page or a cold row inferred authority")
				}
			}
			if page.Next == "" {
				break
			}
			if page.Next == before {
				t.Fatal("session cursor did not advance")
			}
			before = page.Next
		}
	}
	if s.Messages > 0 {
		before := requests.Load()
		s.checkMessages(t, call, metrics)
		n := requests.Load() - before
		if s.AllMessages {
			metrics["count/history-requests"] = float64(n)
		} else if observed {
			metrics["count/detail-requests"] = float64(n)
			if n != 1 {
				t.Fatalf("first history page used %d requests", n)
			}
		}
	}
	if s.Recovery != "" {
		s.checkRecovery(t, data)
		metrics["recovered"] = ms(s.Started)
	}
	shutdown() // include late probes and background work in final counters
	if observed {
		dials, history := startupCount(t, "dials"), startupCount(t, "history")
		metrics["count/ssh-dials"] = float64(dials)
		if s.Messages != 0 {
			metrics["count/detail-pages"] = float64(history)
		}
		if dials != 0 || startupCount(t, "lists") != 0 || startupCount(t, "attempts") != lastAttempts || startupCount(t, "pages") != lastPages {
			t.Fatalf("unexpected SSH dial (%d) or session read", dials)
		}
		if history != int64(metrics["count/detail-requests"]) || startupCount(t, "full") != 0 || startupCount(t, "fallback") != 0 {
			t.Fatalf("unexpected history reads: paged=%d full=%d fallback=%d", history, startupCount(t, "full"), startupCount(t, "fallback"))
		}
		if s.EnabledSSH {
			targets, scans := startupCount(t, "targets"), startupCount(t, "recovery")
			if targets < 2 || scans != 1 {
				t.Fatalf("missing Bot enumeration or recovery: %d/%d", targets, scans)
			}
			metrics["count/bot-enumerations"], metrics["count/recovery-scans"] = float64(targets), float64(scans)
		}
	}
	startupCheck(t, json.NewEncoder(os.Stdout).Encode(metrics))
}

func (s startupCase) checkHome(t *testing.T, body, settingsBody, botBody []byte) {
	t.Helper()
	var settings struct {
		Demo     bool
		Model    string
		Document json.RawMessage
	}
	startupCheck(t, json.Unmarshal(settingsBody, &settings))
	if !settings.Demo || settings.Model != demoLabel || len(settings.Document) == 0 {
		t.Fatal("missing demo settings")
	}
	var bot struct {
		Items, BotMessages []json.RawMessage
		BotRun             any
	}
	startupCheck(t, json.Unmarshal(botBody, &bot))
	if bot.Items == nil || bot.BotMessages == nil || len(bot.Items)+len(bot.BotMessages) != 0 || bot.BotRun != nil {
		t.Fatal("expected the empty Bot home")
	}
	var page struct {
		SSHEnabled *bool
		Projects   []struct{ ID, Name, DefaultWorkspaceID string }
		Workspaces []struct {
			ID, Name, ProjectID, RepositoryID string
			Host, Root, NodeID                string
			Unavailable                       any
		}
		Sessions []json.RawMessage
	}
	startupCheck(t, json.Unmarshal(body, &page))
	if !s.Baseline && (page.SSHEnabled == nil || *page.SSHEnabled != s.EnabledSSH) {
		t.Fatal("unexpected SSH authorization")
	}
	if !s.Baseline && s.Remote {
		if len(page.Workspaces) != 1 {
			t.Fatal("missing offline workspace")
		}
		w := page.Workspaces[0]
		if w.ID != s.WorkspaceID || w.Host != "offline" || w.Root != "/offline" || w.NodeID == "" || w.NodeID == "local" || w.Unavailable != true {
			t.Fatal("offline workspace became available or changed identity")
		}
	}
	if len(page.Workspaces) != s.Workspaces || len(page.Projects) != s.Workspaces ||
		s.Baseline && (page.Sessions == nil || len(page.Sessions) != s.Sessions) || !s.Baseline && page.Sessions != nil {
		t.Fatal("unexpected workspace or session count")
	}
	for i, w := range page.Workspaces {
		p := page.Projects[i]
		if w.ID == "" || p.ID == "" || p.Name != w.Name || w.ProjectID != p.ID || p.DefaultWorkspaceID != w.ID || (w.RepositoryID != "") != s.Git {
			t.Fatalf("workspace %d: wrong project or repository", i)
		}
		if (w.Unavailable != nil) != (s.Remote || s.Baseline && s.Broken && i == 1) {
			t.Fatalf("workspace %d: unexpected availability %v", i, w.Unavailable)
		}
	}
}
