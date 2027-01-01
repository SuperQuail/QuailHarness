package desktop

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

var conflictAssets = fstest.MapFS{
	"index.html":    {Data: []byte(`<script src="./app.js"></script>`)},
	"app.js":        {Data: []byte(`"use strict"`)},
	"app.css":       {Data: []byte(`body{}`)},
	"settings.html": {Data: []byte(`private`)},
}

func conflictFiles() []conflictFile {
	return []conflictFile{
		{Path: "src/main.ts", Reason: "回退开始后已被修改"},
		{Path: "docs/guide.md", Reason: "回退开始后已被删除"},
	}
}

func rollbackConflicts() []app.RollbackConflict {
	return []app.RollbackConflict{
		{Path: "src/main.ts", Reason: "回退开始后已被修改"},
		{Path: "docs/guide.md", Reason: "回退开始后已被删除"},
	}
}

// The exact view the page is allowed to see: two keys per file, no title, no
// capability and no engine-internal identifier.
const conflictView = `{"files":[{"path":"src/main.ts","reason":"回退开始后已被修改"},{"path":"docs/guide.md","reason":"回退开始后已被删除"}]}`

// conflictClient drives one open window the way the page does.
type conflictClient struct{ base, token string }

func openConflict(t *testing.T, link string) conflictClient {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/index.html" ||
		u.RawQuery != "" || u.User != nil || !strings.HasPrefix(u.Fragment, "rollback-conflict/") {
		t.Fatal("unexpected conflict link")
	}
	token := strings.TrimPrefix(u.Fragment, "rollback-conflict/")
	if len(token) < 22 || strings.ContainsAny(token, "/?&#% ") {
		t.Fatal("unsafe capability")
	}
	return conflictClient{"http://" + u.Host, token}
}

func (c conflictClient) path() string { return conflictPath + c.token }

func (c conflictClient) do(t *testing.T, method, path, body string, change func(*http.Request), want int) string {
	t.Helper()
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal("bad request")
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", c.base)
		req.Header.Set("Content-Type", "application/json")
	}
	if change != nil {
		change(req)
	}
	client := http.Client{Timeout: 3 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal("loopback request failed")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		t.Fatalf("%s %s expected %d, got %d, read error %v", method, path, want, res.StatusCode, err)
	}
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" ||
		res.Header.Get("Access-Control-Allow-Origin") != "" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
		strings.Contains(string(data), c.token) {
		t.Fatal("unsafe response")
	}
	return string(data)
}

// reuseAccepted reports whether a claimed window still answered. A listener
// that is already closed counts as refused.
func (c conflictClient) reuseAccepted(t *testing.T, method, body string) bool {
	t.Helper()
	req, err := http.NewRequest(method, c.base+c.path(), strings.NewReader(body))
	if err != nil {
		t.Fatal("bad request")
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", c.base)
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusOK
}

func (c conflictClient) closed(t *testing.T) {
	t.Helper()
	if res, err := (&http.Client{Timeout: time.Second}).Get(c.base + "/index.html"); err == nil {
		res.Body.Close()
		t.Fatal("listener still reachable")
	}
}

func TestConflictWindowAuto(t *testing.T) {
	var c conflictClient
	auto, err := serveConflict(t.Context(), conflictPayload{Files: conflictFiles()}, conflictAssets, func(link string) error {
		c = openConflict(t, link)
		for _, asset := range []string{"/index.html", "/app.js", "/app.css"} {
			if c.do(t, http.MethodGet, asset, "", nil, http.StatusOK) == "" {
				t.Fatal("empty asset")
			}
		}
		if view := c.do(t, http.MethodGet, c.path(), "", nil, http.StatusOK); view != conflictView {
			t.Fatalf("wrong conflict view %s", view)
		}
		if c.do(t, http.MethodPost, c.path(), `{"decision":"auto"}`, nil, http.StatusOK) != `{"ok":true}` {
			t.Fatal("wrong receipt")
		}
		// One decision, once: neither reading the view nor deciding again works.
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if c.reuseAccepted(t, method, `{"decision":"cancel"}`) {
				t.Fatal("decision reused")
			}
		}
		return nil
	})
	if !auto || err != nil || c.base == "" {
		t.Fatalf("auto=%t opened=%t error=%v", auto, c.base != "", err)
	}
	c.closed(t)
}

func TestConflictWindowCancel(t *testing.T) {
	var c conflictClient
	auto, err := serveConflict(t.Context(), conflictPayload{Files: conflictFiles()}, conflictAssets, func(link string) error {
		c = openConflict(t, link)
		if c.do(t, http.MethodGet, c.path(), "", nil, http.StatusOK) != conflictView {
			t.Fatal("wrong conflict view")
		}
		if c.do(t, http.MethodPost, c.path(), `{"decision":"cancel"}`, nil, http.StatusOK) != `{"ok":true}` {
			t.Fatal("wrong receipt")
		}
		return nil
	})
	if auto || err != nil || c.base == "" {
		t.Fatalf("auto=%t error=%v", auto, err)
	}
	c.closed(t)
}

func TestConflictStrictRequests(t *testing.T) {
	var c conflictClient
	const valid = `{"decision":"auto"}`
	auto, err := serveConflict(t.Context(), conflictPayload{Files: conflictFiles()}, conflictAssets, func(link string) error {
		c = openConflict(t, link)
		for _, change := range []func(*http.Request){
			func(r *http.Request) { r.Host = "localhost" },
			func(r *http.Request) { r.Host = "127.0.0.1" },
			func(r *http.Request) { r.Header.Set("Origin", "https://example.invalid") },
			func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		} {
			c.do(t, http.MethodGet, c.path(), "", change, http.StatusForbidden)
			c.do(t, http.MethodPost, c.path(), valid, change, http.StatusForbidden)
		}
		// A decision always carries this origin; a missing one is not "same-origin".
		c.do(t, http.MethodPost, c.path(), valid, func(r *http.Request) { r.Header.Del("Origin") }, http.StatusForbidden)
		c.do(t, http.MethodPost, c.path(), valid, func(r *http.Request) { r.Header.Add("Origin", c.base) }, http.StatusForbidden)
		// Any other capability, an empty one, or a query on top of it.
		for _, path := range []string{conflictPath + "wrong", conflictPath, conflictPath + c.token + "/", c.path() + "?x=1"} {
			c.do(t, http.MethodGet, path, "", nil, http.StatusForbidden)
			c.do(t, http.MethodPost, path, valid, nil, http.StatusForbidden)
		}
		// Only the built page is served, never anything else from the assets FS.
		c.do(t, http.MethodGet, "/settings.html", "", nil, http.StatusNotFound)
		c.do(t, http.MethodGet, "/../app.js", "", nil, http.StatusNotFound)
		c.do(t, http.MethodGet, "/%2e%2e/app.js", "", nil, http.StatusForbidden)
		c.do(t, http.MethodPost, "/index.html", "", nil, http.StatusNotFound)
		c.do(t, http.MethodDelete, c.path(), "", nil, http.StatusMethodNotAllowed)
		c.do(t, http.MethodPost, c.path(), valid, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusUnsupportedMediaType)
		c.do(t, http.MethodPost, c.path(), valid, func(r *http.Request) { r.Header.Set("Content-Type", "application/json; charset=utf-8") }, http.StatusUnsupportedMediaType)
		c.do(t, http.MethodPost, c.path(), valid, func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }, http.StatusUnsupportedMediaType)
		for _, bad := range []string{
			"", "{}", `[]`, `{"decision":""}`, `{"decision":"allow"}`, `{"decision":"AUTO"}`, `{"decision":"true"}`, `{"decision":true}`,
			`{"Decision":"auto"}`, `{"decision":"auto","decision":"cancel"}`, `{"decision":"auto","force":true}`, `{"mode":"auto"}`,
			`{"decision":"auto"} {"decision":"auto"}`, `{"decision":"auto"} ` + strings.Repeat(" ", 2048), `{"decision":"auto"`,
		} {
			c.do(t, http.MethodPost, c.path(), bad, nil, http.StatusBadRequest)
		}
		// Nothing above was recorded, so the first real choice still works.
		if c.do(t, http.MethodPost, c.path(), valid, nil, http.StatusOK) != `{"ok":true}` {
			t.Fatal("wrong receipt")
		}
		return nil
	})
	if !auto || err != nil {
		t.Fatalf("auto=%t error=%v", auto, err)
	}
	c.closed(t)
}

func TestConflictWindowExpiry(t *testing.T) {
	defer func(previous time.Duration) { conflictWindow = previous }(conflictWindow)
	conflictWindow = 300 * time.Millisecond
	var c conflictClient
	auto, err := serveConflict(t.Context(), conflictPayload{Files: conflictFiles()}, conflictAssets, func(link string) error {
		c = openConflict(t, link)
		return nil
	})
	if auto || !errors.Is(err, context.DeadlineExceeded) || c.base == "" {
		t.Fatalf("auto=%t opened=%t error=%v", auto, c.base != "", err)
	}
	if c.reuseAccepted(t, http.MethodPost, `{"decision":"auto"}`) {
		t.Fatal("expired window accepted a decision")
	}
	c.closed(t)
}

func TestConflictWindowCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var c conflictClient
	auto, err := serveConflict(ctx, conflictPayload{Files: conflictFiles()}, conflictAssets, func(link string) error {
		c = openConflict(t, link)
		cancel()
		return nil
	})
	if auto || !errors.Is(err, context.Canceled) || c.base == "" {
		t.Fatalf("auto=%t opened=%t error=%v", auto, c.base != "", err)
	}
	if c.reuseAccepted(t, http.MethodPost, `{"decision":"auto"}`) {
		t.Fatal("closed window accepted a decision")
	}
	c.closed(t)
}

func TestConflictWindowOpenFailure(t *testing.T) {
	var c conflictClient
	auto, err := serveConflict(t.Context(), conflictPayload{Files: conflictFiles()}, conflictAssets, func(link string) error {
		c = openConflict(t, link)
		return errors.New(link)
	})
	if auto || err == nil || strings.Contains(err.Error(), c.token) || strings.Contains(err.Error(), "index.html") || strings.Contains(err.Error(), c.base) {
		t.Fatalf("opener failure leaked the capability: %v", err)
	}
	c.closed(t)
}

func TestConflictWindowRejectsUnusableConflicts(t *testing.T) {
	opened := false
	open := func(string) error { opened = true; return nil }
	for _, payload := range []conflictPayload{{}, {Files: []conflictFile{{Reason: "缺少路径"}}}} {
		if auto, err := serveConflict(t.Context(), payload, conflictAssets, open); auto || !errors.Is(err, core.ErrInvalid) || opened {
			t.Fatalf("accepted unusable conflicts: %v", err)
		}
	}
	if _, err := serveConflict(t.Context(), conflictPayload{Files: conflictFiles()}, fstest.MapFS{}, open); err == nil || opened {
		t.Fatal("opened without the page assets")
	}
	if _, err := serveConflict(t.Context(), conflictPayload{Files: conflictFiles()}, nil, open); !errors.Is(err, core.ErrInvalid) || opened {
		t.Fatal("accepted missing assets")
	}
	if _, err := serveConflict(t.Context(), conflictPayload{Files: conflictFiles()}, conflictAssets, nil); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("accepted a missing opener")
	}
}

func TestConflictChooserOnlyOnConflict(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	opened := 0
	chooser := conflictChooser(ctx, conflictAssets, func(link string) error {
		opened++
		c := openConflict(t, link)
		if c.do(t, http.MethodGet, c.path(), "", nil, http.StatusOK) != conflictView {
			t.Fatal("wrong conflict view")
		}
		if c.do(t, http.MethodPost, c.path(), `{"decision":"auto"}`, nil, http.StatusOK) != `{"ok":true}` {
			t.Fatal("wrong receipt")
		}
		return nil
	})
	// No conflict means no window and no write-back.
	if auto, err := chooser(ctx, nil); auto || err != nil || opened != 0 {
		t.Fatal("opened without a detected conflict")
	}
	if auto, err := chooser(ctx, rollbackConflicts()); !auto || err != nil || opened != 1 {
		t.Fatalf("expected one automatic choice: auto=%t opened=%d error=%v", auto, opened, err)
	}
	// The same rollback can never obtain a second choice.
	if auto, err := chooser(ctx, rollbackConflicts()); auto || err != nil || opened != 1 {
		t.Fatalf("reused a choice: auto=%t opened=%d error=%v", auto, opened, err)
	}
}

func TestConflictChooserCancelNeverAuto(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	opened := 0
	chooser := conflictChooser(ctx, conflictAssets, func(link string) error {
		opened++
		c := openConflict(t, link)
		if c.do(t, http.MethodPost, c.path(), `{"decision":"cancel"}`, nil, http.StatusOK) != `{"ok":true}` {
			t.Fatal("wrong receipt")
		}
		return nil
	})
	if auto, err := chooser(ctx, rollbackConflicts()); auto || err != nil || opened != 1 {
		t.Fatalf("cancelled rollback was authorized: auto=%t error=%v", auto, err)
	}
}

func TestConflictChooserFailsSafeWhenUnanswered(t *testing.T) {
	for _, kind := range []string{"closed", "expired", "open error"} {
		t.Run(kind, func(t *testing.T) {
			defer func(previous time.Duration) { conflictWindow = previous }(conflictWindow)
			if kind == "expired" {
				conflictWindow = 250 * time.Millisecond
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			chooser := conflictChooser(ctx, conflictAssets, func(link string) error {
				openConflict(t, link)
				switch kind {
				case "closed":
					cancel()
				case "open error":
					return errors.New(link)
				}
				return nil
			})
			if auto, err := chooser(ctx, rollbackConflicts()); auto || err == nil {
				t.Fatalf("unanswered rollback was authorized: auto=%t error=%v", auto, err)
			}
		})
	}
}

func TestRollbackWithConflictsRejectsBadArguments(t *testing.T) {
	ctx := t.Context()
	opened := func(string) error { t.Error("opened a window"); return nil }
	var missing *app.Engine
	if _, err := RollbackWithConflicts(ctx, missing, app.RollbackRequest{}, nil, conflictAssets, opened); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("accepted a missing engine")
	}
	if _, err := RollbackWithConflicts(ctx, new(app.Engine), app.RollbackRequest{}, nil, conflictAssets, nil); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("accepted a missing opener")
	}
	if _, err := RollbackWithConflicts(ctx, new(app.Engine), app.RollbackRequest{}, nil, nil, opened); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("accepted missing assets")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := RollbackWithConflicts(cancelled, new(app.Engine), app.RollbackRequest{}, nil, conflictAssets, opened); !errors.Is(err, context.Canceled) {
		t.Fatal("accepted a cancelled context")
	}
}
