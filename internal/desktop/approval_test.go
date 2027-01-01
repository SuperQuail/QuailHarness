package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

const command = `{"argv":["inspect","../outside"],"sandbox_permissions":"require_escalated","justification":"Inspect a file outside the workspace"}`

var assets = fstest.MapFS{
	"index.html":    {Data: []byte(`<script src="./app.js"></script>`)},
	"app.js":        {Data: []byte(`"use strict"`)},
	"app.css":       {Data: []byte(`body{}`)},
	"settings.html": {Data: []byte(`private`)},
}

type runner struct {
	calls       atomic.Int32
	invalid     atomic.Bool
	fail        bool
	finishAfter time.Time
}

func (*runner) CheckWorkspaceCommand(context.Context, core.ToolContext) (core.Decision, error) {
	return core.Decision{Verdict: "ask", Reason: "outside workspace"}, nil
}

func (r *runner) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	r.calls.Add(1)
	if !r.finishAfter.IsZero() {
		select {
		case <-time.After(time.Until(r.finishAfter)):
		case <-ctx.Done():
			r.invalid.Store(true)
			return nil, ctx.Err()
		}
	}
	if !tc.WorkspaceEscalated || tc.Call.Tool.Name != "exec_command" || !strings.Contains(string(tc.Call.Args), "../outside") {
		r.invalid.Store(true)
	}
	if r.fail {
		return nil, errors.New("private runner failure")
	}
	return json.RawMessage(`{"state":"Exited","exit_code":0}`), nil
}

type fixture struct {
	ctx   context.Context
	e     *app.Engine
	store app.Store
	r     *runner
	runID string
	a     app.Approval
}

func start(t *testing.T) fixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	var sent atomic.Bool
	model := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		if sent.Swap(true) {
			return core.Reply{Text: "finished"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{{CallID: "test-command", Tool: core.ToolRef{Name: "exec_command"}, Args: json.RawMessage(command)}}}, nil
	})
	store := app.NewMemoryStore()
	r := new(runner)
	e, err := app.New(model, app.WithStore(store), app.WithWorkspace(t.TempDir(), core.WorkspaceWrite), app.WithRunner(r), app.WithToolset(toolset.Only("exec_command")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	s, err := e.Session(ctx, "desktop-test")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Chat(ctx, "inspect once")
	if err != nil || res.WaitReason != "approval" || r.calls.Load() != 0 {
		t.Fatalf("expected approval, got %s %s %v", res.State, res.WaitReason, err)
	}
	a, err := e.Approvals().Get(ctx, res.ApprovalID)
	if err != nil || !a.WorkspaceEscalation {
		t.Fatal("missing escalation", err)
	}
	return fixture{ctx, e, store, r, res.RunID, a}
}

type browser struct{ base, token string }

func page(t *testing.T, link string) browser {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/index.html" || u.RawQuery != "" || !strings.HasPrefix(u.Fragment, "qh-approval=") {
		t.Fatal("unexpected approval link")
	}
	token := strings.TrimPrefix(u.Fragment, "qh-approval=")
	if len(token) < 22 {
		t.Fatal("short capability")
	}
	return browser{"http://" + u.Host, token}
}
func (b browser) request(t *testing.T, path, body string, change func(*http.Request), want int) string {
	t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	req, err := http.NewRequest(method, b.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal("bad request")
	}
	if path == endpoint {
		req.Header.Set(capability, b.token)
	}
	if method == "POST" {
		req.Header.Set("Origin", b.base)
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
		t.Fatalf("%s expected %d, got %d, read error %v", method, want, res.StatusCode, err)
	}
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" || res.Header.Get("Access-Control-Allow-Origin") != "" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") || strings.Contains(string(data), b.token) {
		t.Fatal("unsafe response")
	}
	return string(data)
}
func (b browser) closed(t *testing.T) {
	client := http.Client{Timeout: time.Second}
	if res, err := client.Get(b.base + "/index.html"); err == nil {
		res.Body.Close()
		t.Fatal("listener still reachable")
	}
}
func body(a app.Approval, choice string) string {
	return fmt.Sprintf(`{"id":%q,"version":%d,"choice":%q}`, a.ID, a.Version, choice)
}

func TestWaitWithApprovals(t *testing.T) {
	for _, tc := range []struct {
		choice, state string
		calls         int32
		fail          bool
	}{{"allow_once", "Approved", 1, false}, {"deny", "Denied", 0, false}, {"allow_once", "Approved", 1, true}} {
		t.Run(fmt.Sprintf("%s/failure=%t", tc.choice, tc.fail), func(t *testing.T) {
			f := start(t)
			f.r.fail = tc.fail
			var b browser
			result, err := WaitWithApprovals(f.ctx, f.e, f.runID, assets, func(link string) error {
				if b.base != "" {
					t.Fatal("approval reopened")
				}
				b = page(t, link)
				for _, path := range []string{"/index.html", "/app.js", "/app.css"} {
					b.request(t, path, "", nil, 200)
				}
				var got map[string]any
				if json.Unmarshal([]byte(b.request(t, endpoint, "", nil, 200)), &got) != nil || len(got) != 10 || got["id"] != f.a.ID || got["command"] != f.a.Command || got["version"] != float64(f.a.Version) || got["root"] != f.a.Root || got["applicant"] != f.a.Applicant || got["risk"] != f.a.Risk || got["expires_at"] != f.a.ExpiresAt.UTC().Format(time.RFC3339Nano) || got["review_id"] != "" || got["arguments"] != "" || got["purpose"] != f.a.Purpose {
					t.Fatal("wrong approval view")
				}
				if b.request(t, endpoint, body(f.a, tc.choice), nil, 200) != `{"state":"`+tc.state+`"}` {
					t.Fatal("wrong receipt")
				}
				return nil
			})
			if err != nil || result.State != "Succeeded" || result.Text != "finished" || f.r.calls.Load() != tc.calls || f.r.invalid.Load() {
				t.Fatalf("state=%s calls=%d invalid=%t error=%v", result.State, f.r.calls.Load(), f.r.invalid.Load(), err)
			}
			b.closed(t)
			if _, err := ReviewWorkspaceCommand(f.ctx, f.e, f.a.ID, assets, func(string) error { t.Fatal("reopened"); return nil }); err == nil {
				t.Fatal("accepted resolved approval")
			}
		})
	}
}

func TestStrictRequests(t *testing.T) {
	f := start(t)
	rec, err := ReviewWorkspaceCommand(f.ctx, f.e, f.a.ID, assets, func(link string) error {
		b := page(t, link)
		valid := body(f.a, "allow_once")
		for _, change := range []func(*http.Request){
			func(r *http.Request) { r.Header.Del(capability) },
			func(r *http.Request) { r.Header.Set(capability, "invalid") },
			func(r *http.Request) { r.Host = "localhost" },
			func(r *http.Request) { r.Header.Set("Origin", "https://example.invalid") },
			func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		} {
			b.request(t, endpoint, "", change, 403)
			b.request(t, endpoint, valid, change, 403)
		}
		b.request(t, endpoint, valid, func(r *http.Request) { r.Header.Del("Origin") }, 403)
		b.request(t, endpoint, valid, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415)
		b.request(t, "/settings.html", "", nil, 404)
		b.request(t, "/../app.js", "", nil, 404)
		b.request(t, "/%2e%2e/app.js", "", nil, 403)
		for _, bad := range []string{valid + "{}", valid + strings.Repeat(" ", 1024), strings.Replace(valid, "id", "ID", 1), strings.Replace(valid, f.a.ID, "other", 1), strings.Replace(valid, `"version":1`, `"version":2`, 1), body(f.a, "allow"), `{"mode":"full_access",` + valid[1:], `{"command":"echo",` + valid[1:], `{"choice":"deny",` + valid[1:]} {
			b.request(t, endpoint, bad, nil, 400)
		}
		if f.r.calls.Load() != 0 {
			t.Fatal("executed before approval")
		}
		b.request(t, endpoint, valid, nil, 200)
		b.request(t, endpoint, valid, nil, 410)
		return nil
	})
	if err != nil || rec.ID != f.a.ID || rec.State != "Approved" || f.r.calls.Load() != 1 {
		t.Fatal("expected one decision", err)
	}
}

func TestDecisionDeadline(t *testing.T) {
	f := start(t)
	expires := time.Now().Add(750 * time.Millisecond)
	f.setExpiry(t, expires)
	f.r.finishAfter = expires.Add(75 * time.Millisecond)
	links := make(chan string, 1)
	done := make(chan outcome, 1)
	go func() {
		rec, err := ReviewWorkspaceCommand(f.ctx, f.e, f.a.ID, assets, func(link string) error { links <- link; return nil })
		done <- outcome{rec, err}
	}()
	select {
	case link := <-links:
		b := page(t, link)
		if b.request(t, endpoint, body(f.a, "allow_once"), nil, 200) != `{"state":"Approved"}` {
			t.Fatal("incomplete response")
		}
		result := <-done
		if result.err != nil || result.receipt.State != "Approved" || f.r.invalid.Load() || f.r.calls.Load() != 1 {
			t.Fatal("decision expiry interrupted execution")
		}
		b.closed(t)
	case <-done:
		t.Fatal("no popup")
	case <-f.ctx.Done():
		t.Fatal("popup timed out")
	}
}

func (f fixture) setExpiry(t *testing.T, expires time.Time) {
	t.Helper()
	err := f.store.Update(f.ctx, func(tx app.Transaction) error {
		data, err := tx.Get("approvals", f.a.ID)
		if err != nil {
			return err
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		row["ExpiresAt"], _ = json.Marshal(expires)
		data, err = json.Marshal(row)
		if err != nil {
			return err
		}
		return tx.Put("approvals", f.a.ID, data)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUnclaimedExpiry(t *testing.T) {
	f := start(t)
	f.setExpiry(t, time.Now().Add(400*time.Millisecond))
	var b browser
	_, err := ReviewWorkspaceCommand(f.ctx, f.e, f.a.ID, assets, func(link string) error { b = page(t, link); return nil })
	if !errors.Is(err, context.DeadlineExceeded) || b.base == "" || f.ctx.Err() != nil || f.r.calls.Load() != 0 {
		t.Fatal("unclaimed approval did not time out safely")
	}
	b.closed(t)
}

func TestNoDecision(t *testing.T) {
	for _, kind := range []string{"expired", "stale", "cancel", "open error"} {
		t.Run(kind, func(t *testing.T) {
			f := start(t)
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			if kind == "expired" {
				f.setExpiry(t, time.Now().Add(-time.Second))
			}
			var b browser
			_, err := ReviewWorkspaceCommand(ctx, f.e, f.a.ID, assets, func(link string) error {
				b = page(t, link)
				switch kind {
				case "expired":
					t.Fatal("opened expired approval")
				case "stale":
					f.setExpiry(t, time.Now().Add(-time.Second))
					b.request(t, endpoint, body(f.a, "allow_once"), nil, 409)
				case "cancel":
					cancel()
				case "open error":
					return errors.New(link)
				}
				return nil
			})
			if err == nil || strings.Contains(err.Error(), "qh-approval") || f.r.calls.Load() != 0 {
				t.Fatal("failed to reject safely")
			}
			if kind != "expired" {
				b.closed(t)
			}
			list, err := f.e.Approvals().Pending(f.ctx, "")
			if err != nil || len(list) != 1 {
				t.Fatal("approval was consumed")
			}
		})
	}
}
