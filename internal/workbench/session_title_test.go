package workbench

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func titleEngine(t *testing.T, cfg app.Config) *app.Engine {
	t.Helper()
	e, err := app.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

func titleRequest(t *testing.T, e *app.Engine, title, text string) request {
	t.Helper()
	s, err := e.Sessions().Create(t.Context(), app.SessionConfig{Scope: "workspace", Title: title})
	if err != nil {
		t.Fatal(err)
	}
	return request{Op: "send", WorkspaceID: s.Scope, SessionID: s.ID, Text: text, Key: s.ID}
}

func checkSessionTitle(t *testing.T, e *app.Engine, q request, want string, version int64) {
	t.Helper()
	s, err := e.Sessions().Get(t.Context(), q.SessionID)
	if err != nil || s.Title != want || !utf8.ValidString(s.Title) || s.Version != version {
		t.Fatalf("want %q at version %d, got %+v (%v)", want, version, s, err)
	}
}

func TestRenameSessionChecksScopeAndVersion(t *testing.T) {
	e := titleEngine(t, app.Config{DataDir: t.TempDir(), ModelID: "mock/demo", Mode: core.ReadOnly})
	ctx := context.WithValue(t.Context(), stateEngines{}, map[string]*app.Engine{"workspace": e, "other": e})
	h := &host{}
	q := titleRequest(t, e, "old", "")
	q.Op, q.WorkspaceID, q.Name, q.Version = "renameSession", "other", " renamed ", 1
	if v, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) || v != nil {
		t.Fatal(v, err)
	}
	q.WorkspaceID = "workspace"
	got, err := h.call(ctx, q, nil)
	if err != nil || got["id"] != q.SessionID || got["title"] != "renamed" || got["sessionVersion"] != int64(2) {
		t.Fatal(got, err)
	}
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	checkSessionTitle(t, e, q, "renamed", 2)
	if events := replayState(t, h, 0); len(events) != 2 || events[1]["kind"] != "ready" || events[0]["kind"] != "session.updated" || events[0]["sessionID"] != q.SessionID {
		t.Fatal(events)
	}
}

func TestSessionTitleLocalAndReplay(t *testing.T) {
	ctx := t.Context()
	h := &host{}
	e := titleEngine(t, app.Config{ModelID: "mock/demo"})
	q := titleRequest(t, e, "", "  修复\t  "+strings.Repeat("🐦", 60)+"\nprivate details")
	q.Version = 9
	if _, err := h.direct(ctx, e, q); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	checkSessionTitle(t, e, q, "", 1)
	q.Version = 1
	if _, err := h.direct(ctx, e, q); err != nil {
		t.Fatal(err)
	}
	checkSessionTitle(t, e, q, "修复 "+strings.Repeat("🐦", 45), 2)

	// Replaying a send admitted without the title hook cannot backfill it.
	q = titleRequest(t, e, "", "old message")
	s, err := e.Sessions().Get(ctx, q.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Chat(ctx, q.Text, app.Key("workbench/"+q.Key))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := h.direct(ctx, e, q); err != nil || got["runID"] != r.RunID {
		t.Fatal(got, err)
	}
	checkSessionTitle(t, e, q, "", 2)
	q.Text, q.Key = "next message", "next"
	if _, err := h.direct(ctx, e, q); err != nil {
		t.Fatal(err)
	}
	checkSessionTitle(t, e, q, "", 3)
}

// Bind an in-process fake to exactly one enabled host route. The main run
// uses a separate model and there is no provider connection.
func titleHost(t *testing.T, id string, model core.ModelFunc) *host {
	t.Helper()
	h := policyHost(t)
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.ToolModel = id })
	h.fallbackID, h.fallback = h.models().pins[id], model
	return h
}

func TestSessionTitleConcurrentSends(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type call struct {
			req  core.Request
			done chan string
		}
		calls := make(chan call, 8)
		h := titleHost(t, "audit", func(ctx context.Context, req core.Request) (core.Reply, error) {
			c := call{req, make(chan string, 1)}
			calls <- c
			select {
			case result := <-c.done:
				return core.Reply{Text: result}, nil
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			}
		})
		finish := make(chan struct{})
		main := core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
			select {
			case <-finish:
				return core.Reply{Text: "main reply"}, nil
			case <-ctx.Done():
				return core.Reply{}, ctx.Err()
			}
		})
		e := titleEngine(t, app.Config{Model: main, ModelID: h.models().selected})
		first := titleRequest(t, e, "", "修复索引\nprivate data")
		first.Attachments = []uploadPart{{Name: "private.txt", MIME: "text/plain", Data: base64.StdEncoding.EncodeToString([]byte("attachment content"))}}
		fileOnly := titleRequest(t, e, "", "")
		fileOnly.Attachments = first.Attachments
		second := titleRequest(t, e, "", strings.Repeat("文", 200)+"private tail")
		named := titleRequest(t, e, "用户标题", "unchanged")
		for _, q := range []request{first, first, second, named, fileOnly} {
			ctx, cancel := context.WithCancel(t.Context())
			_, err := h.direct(ctx, e, q)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		checkSessionTitle(t, e, first, "修复索引", 2)
		checkSessionTitle(t, e, second, strings.Repeat("文", 48), 2)
		checkSessionTitle(t, e, named, "用户标题", 2)
		checkSessionTitle(t, e, fileOnly, "", 2)
		if len(calls) != 2 {
			t.Fatalf("got %d title calls", len(calls))
		}
		a, b := <-calls, <-calls
		for i, req := range []core.Request{a.req, b.req} {
			want := []string{"修复索引", strings.Repeat("文", 160)}[i]
			if len(req.Tools) != 0 || len(req.Messages) != 1 || req.Messages[0].Role != "user" ||
				req.Messages[0].Text != want || len(req.Messages[0].Parts) != 0 ||
				len(req.Instructions) != 1 || !strings.Contains(req.Instructions[0].Content, "same language") {
				t.Fatal(req)
			}
		}
		b.done <- "文档整理"
		synctest.Wait()
		checkSessionTitle(t, e, first, "修复索引", 2)
		checkSessionTitle(t, e, second, "文档整理", 2)
		a.done <- "索引修复"
		synctest.Wait()
		checkSessionTitle(t, e, first, "索引修复", 2)
		if _, err := e.ActiveRun(t.Context(), first.SessionID); err != nil {
			t.Fatal(err)
		}
		close(finish)
		synctest.Wait()
		checkSessionTitle(t, e, first, "索引修复", 2)
		checkSessionTitle(t, e, second, "文档整理", 2)
	})
}

func TestSessionTitleExplicitToolModel(t *testing.T) {
	h := policyHost(t)
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	var models []string
	http.DefaultTransport = testTransport(func(r *http.Request) (*http.Response, error) {
		var wire struct {
			Model    string
			Messages []struct{ Role, Content string }
			Tools    json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil || len(wire.Tools) != 0 ||
			len(wire.Messages) != 2 || wire.Messages[0].Role != "system" || wire.Messages[1].Role != "user" || wire.Messages[1].Content != "text" {
			t.Errorf("unexpected title request: %+v (%v)", wire, err)
			return nil, errors.New("invalid title request")
		}
		models = append(models, wire.Model)
		body := `{"choices":[{"message":{"role":"assistant","content":"short title"},"finish_reason":"stop"}]}`
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	synctest.Test(t, func(t *testing.T) {
		e := titleEngine(t, app.Config{ModelID: "mock/demo"})
		send := func(want string) {
			t.Helper()
			q := titleRequest(t, e, "", "text")
			if _, err := h.direct(t.Context(), e, q); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			checkSessionTitle(t, e, q, want, 2)
		}
		for _, id := range []string{"audit", "primary"} {
			savePolicy(t, h, func(d *settings.Document) { d.Catalog.ToolModel, d.Catalog.ApprovalModel = id, "primary" })
			send("short title")
		}
		if strings.Join(models, ",") != "remote-b,remote-a" {
			t.Fatal(models)
		}
		stale := h.titleConfig()
		h.demo = true
		if h.titleConfig().ToolModelID != "" {
			t.Fatal("demo selected a title model")
		}
		send("text")
		h.demo = false
		for _, id := range []string{"", "off", "unavailable"} {
			savePolicy(t, h, func(d *settings.Document) { d.Catalog.ToolModel = id })
			if h.titleConfig().ToolModelID != "" {
				t.Fatalf("implicit model for %q", id)
			}
			send("text")
		}
		q := titleRequest(t, e, "", "text")
		s, err := e.Sessions().Get(t.Context(), q.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		before := s.Version
		r, err := s.Send(t.Context(), q.Text)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.AutoTitle(t.Context(), app.TitleRequest{
			WorkspaceID: s.Scope, RunID: r.ID, Text: q.Text, BeforeVersion: before,
			Config: func() app.TitleConfig { return stale },
		}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		checkSessionTitle(t, e, q, "text", 2)
		if len(models) != 2 {
			t.Fatal("stale tool binding or implicit title model")
		}
	})
}

func TestSessionTitleSettingsChangedDuringGeneration(t *testing.T) {
	for _, change := range []string{"route", "store"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				calls := 0
				h := titleHost(t, "audit", func(context.Context, core.Request) (core.Reply, error) {
					calls++
					<-release
					return core.Reply{Text: "stale title"}, nil
				})
				e := titleEngine(t, app.Config{ModelID: "mock/demo"})
				q := titleRequest(t, e, "", "local")
				if _, err := h.direct(t.Context(), e, q); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if calls != 1 {
					t.Fatalf("expected one title request, got %d", calls)
				}
				if change == "route" {
					savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[0].Models[1].Request = "new-route" })
				} else {
					other := policyHost(t)
					savePolicy(t, other, func(d *settings.Document) { d.Catalog.ToolModel = "audit" })
					if other.store().Snapshot().Version != h.store().Snapshot().Version {
						t.Fatal("expected equal settings versions across stores")
					}
					h.setSettings(other.store())
				}
				close(release)
				synctest.Wait()
				checkSessionTitle(t, e, q, "local", 2)
			})
		})
	}
}

func TestSessionTitleFailureKeepsLocal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reply core.Reply
		var calls int
		stopped := make(chan error, 1)
		h := titleHost(t, "audit", func(ctx context.Context, _ core.Request) (core.Reply, error) {
			calls++
			switch reply.Text {
			case "failure":
				return core.Reply{}, errors.New("private error")
			case "panic":
				panic("provider panic")
			case "timeout", "shutdown":
				<-ctx.Done()
				stopped <- ctx.Err()
				return core.Reply{Text: "late title"}, nil
			}
			return reply, nil
		})
		life, stop := context.WithCancel(t.Context())
		defer stop()
		h.life = life
		e := titleEngine(t, app.Config{ModelID: "mock/demo"})
		for i, bad := range []core.Reply{
			{Text: "failure"}, {Text: "timeout"}, {Text: "panic"}, {}, {Text: "first\nsecond"}, {Text: "bad\x00title"},
			{Text: "bad\u202etitle"}, {Text: "bad\xff"}, {Text: "<script>text</script>"}, {Text: `{"title":"data"}`},
			{Text: strings.Repeat("字", 49)}, {Text: "partial", StopReason: "length"},
			{Text: "**formatted**"}, {Text: "Title: label"}, {Text: "```html"},
			{Text: "call", Calls: []core.ProposedCall{{CallID: "unexpected"}}}, {Text: "shutdown"},
		} {
			reply = bad
			q := titleRequest(t, e, "", "local")
			if _, err := h.direct(t.Context(), e, q); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if calls != i+1 {
				t.Fatalf("got %d calls at case %d", calls, i)
			}
			if bad.Text == "timeout" || bad.Text == "shutdown" {
				want := context.DeadlineExceeded
				if bad.Text == "shutdown" {
					stop()
					want = context.Canceled
				}
				if got := <-stopped; got != want {
					t.Fatalf("got %v, want %v", got, want)
				}
				synctest.Wait()
			}
			checkSessionTitle(t, e, q, "local", 2)
		}
	})
}
