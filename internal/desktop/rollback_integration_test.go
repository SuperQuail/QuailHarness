package desktop_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/desktop"
	"github.com/superquail/quailharness/runner/local"
)

// Both edits touch the same line, so the line merger cannot resolve them.
const (
	originalNote = "color=blue size=S\n"
	firstNote    = "color=red size=S\n"
	secondNote   = "color=red size=L\n"
	mergedNote   = "color=blue size=L\n"
	laterFile    = "created by the second session\n"
)

func TestRollbackSessionsHTTP(t *testing.T) {
	live := os.Getenv("QH_ROLLBACK_LIVE") == "1"
	for _, scenario := range []string{"cancel_then_auto_and_redo", "stale", "read_only", "stale_and_read_only"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			root := t.TempDir()
			note := filepath.Join(root, "note.txt")
			if err := os.WriteFile(note, []byte(originalNote), 0600); err != nil {
				t.Fatal(err)
			}
			runner, err := local.New(local.Config{Root: root, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			var chatCalls atomic.Int32
			chat := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				chatCalls.Add(1)
				last := req.Messages[len(req.Messages)-1]
				switch last.Role {
				case "user":
					var call core.ProposedCall
					if err := json.Unmarshal([]byte(last.Text), &call); err != nil {
						return core.Reply{}, err
					}
					if call.CallID == "write-note.txt" {
						return core.Reply{Calls: []core.ProposedCall{{CallID: "read", Tool: core.ToolRef{Name: "read_file"}, Args: json.RawMessage(`{"path":"note.txt"}`)}}}, nil
					}
					return core.Reply{Calls: []core.ProposedCall{call}}, nil
				case "tool":
					if len(last.Parts) == 1 && !last.Parts[0].Failed && !strings.Contains(last.Text, `"version"`) {
						if last.Parts[0].Tool.Name == "read_file" {
							var call core.ProposedCall
							var page, target struct{ Path, Content string }
							if json.Unmarshal([]byte(req.Messages[len(req.Messages)-3].Text), &call) != nil || json.Unmarshal(call.Args, &target) != nil ||
								json.Unmarshal([]byte(last.Text), &page) != nil || page.Path != target.Path ||
								(target.Content == firstNote && page.Content != originalNote) || (target.Content == secondNote && page.Content != firstNote) {
								return core.Reply{}, errors.New("write did not see the preceding file contents")
							}
							return core.Reply{Calls: []core.ProposedCall{call}}, nil
						}
						return core.Reply{Text: last.Text}, nil
					}
				}
				return core.Reply{}, fmt.Errorf("unexpected chat result: %+v", last)
			})
			e, err := app.New(chat, app.WithWorkspace(root, core.WorkspaceWrite), app.WithRunner(runner), app.WithToolset(toolset.Only("read_file", "write_file")))
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			a, err := e.Sessions().Create(ctx, app.SessionConfig{ID: "earlier", Scope: "project"})
			if err != nil {
				t.Fatal(err)
			}
			b, err := e.Sessions().Create(ctx, app.SessionConfig{ID: "later", Scope: "project"})
			if err != nil || a.ID == b.ID {
				t.Fatalf("second session: %v, err=%v", b, err)
			}
			write := func(s *app.Session, path, text string) {
				t.Helper()
				data, err := json.Marshal(map[string]string{"path": path, "content": text})
				if err != nil {
					t.Fatal(err)
				}
				msg, err := json.Marshal(core.ProposedCall{CallID: "write-" + path, Tool: core.ToolRef{Name: "write_file"}, Args: data})
				if err != nil {
					t.Fatal(err)
				}
				run, err := s.Chat(ctx, string(msg))
				var out struct {
					Path  string
					Bytes int
				}
				if err != nil || run.State != "Succeeded" || json.Unmarshal([]byte(run.Text), &out) != nil || out.Path != path || out.Bytes != len(text) || strings.Contains(run.Text, "sha256:") {
					t.Fatalf("write %s: %+v, err=%v", path, run, err)
				}
			}
			write(a, "note.txt", firstNote)
			write(b, "note.txt", secondNote)
			write(b, "later.txt", laterFile)
			beforeCalls := chatCalls.Load()
			req := app.RollbackRequest{SessionID: a.ID}
			sets, err := e.ChangeSets(ctx, req)
			if err != nil || len(sets) != 1 || len(sets[0].Changes) != 1 || sets[0].Changes[0].Path != "note.txt" {
				t.Fatalf("earlier session changes: %+v, err=%v", sets, err)
			}
			var calls atomic.Int32
			var authorized atomic.Bool
			model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
				if calls.Add(1) != 1 || !authorized.Load() || len(r.Tools) != 0 || len(r.Messages) != 1 || r.Messages[0].Role != "user" {
					return core.Reply{}, errors.New("unexpected merge call")
				}
				var files []struct{ Path, Base, Target, Current string }
				if err := json.Unmarshal([]byte(r.Messages[0].Text), &files); err != nil || len(files) != 1 || files[0].Path != "note.txt" || files[0].Base != firstNote || files[0].Target != originalNote || files[0].Current != secondNote {
					return core.Reply{}, fmt.Errorf("unexpected merge input: %s", r.Messages[0].Text)
				}
				f := files[0]
				merged := strings.Replace(f.Current, strings.Fields(f.Base)[0], strings.Fields(f.Target)[0], 1)
				data, err := json.Marshal(map[string]any{"files": []map[string]string{{"path": f.Path, "content": merged}}})
				return core.Reply{Text: string(data)}, err
			})
			check := func(text string, n int32) {
				t.Helper()
				for path, want := range map[string]string{"note.txt": text, "later.txt": laterFile} {
					if got, err := os.ReadFile(filepath.Join(root, path)); err != nil || string(got) != want {
						t.Fatalf("%s = %q, want %q, err=%v", path, got, want, err)
					}
				}
				if calls.Load() != n || chatCalls.Load() != beforeCalls {
					t.Fatalf("merge calls = %d, want %d, extra chat calls = %d", calls.Load(), n, chatCalls.Load()-beforeCalls)
				}
			}
			check(secondNote, 0)
			// Identical bytes alone would miss a rewrite on cancel or denial.
			unchanged := func(path string) func() {
				t.Helper()
				before, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				return func() {
					t.Helper()
					after, err := os.Stat(path)
					if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
						t.Fatalf("unexpected rewrite of %s: %v", path, err)
					}
				}
			}
			checkNote := unchanged(note)
			checkLater := unchanged(filepath.Join(root, "later.txt"))
			var assets fs.FS = fstest.MapFS{"index.html": {Data: []byte("offline")}, "app.js": {}, "app.css": {}}
			if live {
				assets = os.DirFS(filepath.Join("..", "..", "dist"))
			}
			if scenario == "read_only" {
				if _, err := e.Policy().Set(ctx, a.Scope, core.ReadOnly); err != nil {
					t.Fatal(err)
				}
				_, err := desktop.RollbackWithConflicts(ctx, e, req, model, assets, func(string) error {
					t.Error("opened conflict UI for a read-only session")
					return core.ErrDenied
				})
				if !errors.Is(err, core.ErrDenied) {
					t.Fatalf("read-only rollback: %v", err)
				}
				check(secondNote, 0)
				checkNote()
				checkLater()
				return
			}
			stale := scenario == "stale" || scenario == "stale_and_read_only"
			popup := func(decision string) (app.RollbackResult, error) {
				t.Helper()
				ctx, stop := context.WithCancel(ctx)
				opened := make(chan string, 1)
				done := make(chan struct{})
				var result app.RollbackResult
				var hostErr error
				go func() {
					defer close(done)
					result, hostErr = desktop.RollbackWithConflicts(ctx, e, req, model, assets, func(link string) error {
						opened <- link
						return nil
					})
				}()
				defer func() { stop(); <-done }()
				select {
				case link := <-opened:
					endpoint := rollbackHTTPConflict(t, ctx, link)
					submit := func() []byte {
						return rollbackHTTPCall(t, ctx, endpoint, `{"decision":"`+decision+`"}`)
					}
					if live {
						submit = rollbackBrowser(t, ctx, link, decision)
					}
					check(secondNote, 0)
					checkNote()
					checkLater()
					select {
					case <-done:
						t.Fatalf("returned before decision: %+v, %v", result, hostErr)
					default:
					}
					if stale {
						if err := os.WriteFile(note, []byte("external edit\n"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					if scenario == "stale_and_read_only" {
						if _, err := e.Policy().Set(ctx, a.Scope, core.ReadOnly); err != nil {
							t.Fatal(err)
						}
					}
					authorized.Store(decision == "auto" && !stale)
					data := submit()
					var receipt struct{ OK bool }
					if json.Unmarshal(data, &receipt) != nil || !receipt.OK {
						t.Fatalf("missing %s receipt", decision)
					}
				case <-done:
					t.Fatalf("missing popup: %+v, %v", result, hostErr)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				<-done
				return result, hostErr
			}
			if stale {
				want := core.ErrConflict
				if scenario == "stale_and_read_only" {
					want = core.ErrDenied
				}
				res, err := popup("auto")
				if !errors.Is(err, want) {
					t.Fatalf("stale rollback: %+v, %v", res, err)
				}
				check("external edit\n", 0)
				return
			}
			res, err := popup("cancel")
			if err != nil || res.State != "Cancelled" || res.ID != "" {
				t.Fatalf("cancel: %+v, %v", res, err)
			}
			check(secondNote, 0)
			checkNote()
			checkLater()
			res, err = popup("auto")
			if err != nil || res.State != "Applied" || res.ID == "" || res.Before == res.After || len(res.ChangeSetIDs) != 1 || res.ChangeSetIDs[0] != sets[0].ID {
				t.Fatalf("auto: %+v, %v", res, err)
			}
			check(mergedNote, 1)
			req.RollbackID = res.ID
			redo, err := e.Redo(ctx, req, nil, model)
			if err != nil || redo.State != "Applied" || redo.Before != res.After || redo.After != res.Before {
				t.Fatalf("redo: %+v, %v", redo, err)
			}
			check(secondNote, 1)
			// A retry of the same redo must not overwrite subsequent work.
			if err := os.WriteFile(note, []byte("after redo\n"), 0600); err != nil {
				t.Fatal(err)
			}
			again, err := e.Redo(ctx, req, nil, model)
			if err != nil || again.ID != redo.ID {
				t.Fatalf("redo retry: %+v, %v", again, err)
			}
			check("after redo\n", 1)
		})
	}
}

// Keep the capability off argv and out of diagnostics. Pause the real page
// until Go has checked the pending rollback and applied any external edit.
func rollbackBrowser(t *testing.T, ctx context.Context, link, decision string) func() []byte {
	t.Helper()
	cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "tests", "rollback-live.cjs"))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			in.Close()
			cmd.Wait()
		}
	})
	lines := bufio.NewScanner(out)
	if _, err := fmt.Fprintln(in, link); err != nil || !lines.Scan() || lines.Text() != "ready" {
		t.Fatal("Chrome did not show the note.txt conflict")
	}
	return func() []byte {
		t.Helper()
		_, err := fmt.Fprintln(in, decision)
		in.Close()
		if err != nil || !lines.Scan() || cmd.Wait() != nil {
			t.Fatalf("browser failed to submit %s", decision)
		}
		return lines.Bytes()
	}
}

func rollbackHTTPConflict(t *testing.T, ctx context.Context, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Path != "/index.html" || !strings.HasPrefix(u.Fragment, "rollback-conflict/") || u.Fragment == "rollback-conflict/" {
		t.Fatal("unexpected conflict link")
	}
	endpoint := "http://" + u.Host + "/" + u.Fragment
	body := rollbackHTTPCall(t, ctx, endpoint, "")
	var view struct {
		Files []struct{ Path, Reason string } `json:"files"`
	}
	if json.Unmarshal(body, &view) != nil || len(view.Files) != 1 || view.Files[0].Path != "note.txt" || view.Files[0].Reason == "" {
		t.Fatal("unexpected conflict payload")
	}
	return endpoint
}

func rollbackHTTPCall(t *testing.T, ctx context.Context, endpoint, body string) []byte {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatal("invalid conflict request")
	}
	req.Header.Set("Origin", "http://"+req.URL.Host)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("conflict %s failed (%T)", method, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode/100 != 2 {
		t.Fatalf("conflict %s: status %d, err=%T", method, resp.StatusCode, err)
	}
	return data
}
