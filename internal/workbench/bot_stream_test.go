package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

// Two loopback connections exercise the actual provider SSE parser, Bot route,
// authenticated NDJSON endpoint, flushes and explicit cancellation. The next
// provider fragment cannot exist until the client has read the last preview.
func TestBotStreamLoopback(t *testing.T) {
	for _, mode := range []string{"complete", "broken", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			h, c := probeHost(t, false)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			var calls atomic.Int32
			showText := make(chan struct{})
			next, finish, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Stream bool }
				if calls.Add(1) != 1 || json.NewDecoder(r.Body).Decode(&body) != nil || !body.Stream {
					t.Error("expected exactly one streaming completion")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, `data: {"choices":[{"delta":{"reasoning_content":"先检查","encrypted_content":"private"}}]}`+"\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-showText:
				case <-ctx.Done():
					return
				case <-r.Context().Done():
					return
				}
				for i, fragment := range []string{`{"action":"chat","answer":"早\uD83D`, `\uDE80\n安\""}`} {
					content, _ := json.Marshal(fragment)
					fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", content)
					w.(http.Flusher).Flush()
					select {
					case <-[]chan struct{}{next, finish}[i]:
					case <-r.Context().Done():
						close(stopped)
						return
					case <-ctx.Done():
						return
					}
				}
				if mode == "complete" {
					fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
				}
			}))
			defer provider.Close()
			client, err := core.NewModel(core.ModelConfig{Protocol: "openai", Endpoint: provider.URL, RemoteID: "local", HTTPClient: provider.Client()})
			if err != nil {
				t.Fatal(err)
			}
			h.fallback, h.fallbackID = client, "local"
			returned := make(chan error, 1)
			c.p.call = func(ctx context.Context, q request, emit func(object) error) (object, error) {
				out, err := h.call(ctx, q, emit)
				if q.Op == "botStream" {
					returned <- err
				}
				return out, err
			}
			server := httptest.NewServer(c.p)
			defer server.Close()
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/workbench", strings.NewReader(`{"op":"botStream","key":"one","text":"你好"}`))
			if err != nil {
				t.Fatal(err)
			}
			authorize(req, c.p.host, c.p.token)
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-ndjson" {
				t.Fatal(resp.StatusCode, resp.Header)
			}
			dec := json.NewDecoder(resp.Body)
			read := func() object {
				t.Helper()
				var row object
				if err := dec.Decode(&row); err != nil {
					t.Fatal(err)
				}
				return row
			}
			preview := func(want string) {
				t.Helper()
				row := read()
				turn, ok := row["turn"].(map[string]any)
				if !ok || row["kind"] != "bot.preview" || turn["reasoningSummary"] != "先检查" || turn["reasoningKind"] != "thinking" || turn["runID"] != "one" || (want != "" && turn["text"] != want) || (want == "" && turn["text"] != nil) {
					t.Fatal(row)
				}
			}
			preview("")
			close(showText)
			preview("早")
			const answer = "早🚀\n安\""
			if mode == "disconnect" {
				resp.Body.Close()
				select {
				case err := <-returned:
					if !errors.Is(err, context.Canceled) {
						t.Fatal("subscription did not close", err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				active, err := h.bot.ActiveTurn(ctx)
				if err != nil || active == nil {
					t.Fatal("disconnect discarded the active turn", err)
				}
				if _, err := h.botControl(ctx, request{RunID: "one", Version: active.Version, Key: "stop", Action: "cancel"}); err != nil {
					t.Fatal(err)
				}
				select {
				case <-stopped:
				case <-ctx.Done():
					t.Fatal("provider did not see explicit cancellation")
				}
			} else {
				close(next)
				preview(answer)
				if history, err := h.bot.History(ctx); err != nil || len(history) != 0 {
					t.Fatal("unconfirmed preview in history", history, err)
				}
				close(finish)
				row := read()
				if mode == "complete" {
					items, ok := row["items"].([]any)
					if row["reasoningSummary"] != "先检查" || row["reasoningKind"] != "thinking" || row["kind"] != "bot.done" || row["text"] != answer || !ok || len(items) != 0 {
						t.Fatal(row)
					}
				} else if reason, _ := row["error"].(string); reason == "" || strings.Contains(reason, "private") || row["kind"] == "bot.done" {
					t.Fatal(row)
				}
				if err := dec.Decode(new(object)); err != io.EOF {
					t.Fatal("unexpected frame", err)
				}
			}
			if mode != "disconnect" {
				select {
				case err := <-returned:
					if (err == nil) != (mode == "complete") {
						t.Fatal("unexpected handler result", err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			history, err := h.bot.History(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "complete" {
				if len(history) != 1 || history[0].Reply.Text != answer {
					t.Fatal(history)
				}
				if replay := c.ok(object{"op": "bot", "key": "one", "text": "你好"}); replay["text"] != answer {
					t.Fatal(replay)
				}
			} else if mode == "disconnect" {
				if len(history) != 1 || !history[0].Stopped || history[0].Request.Text != "你好" || history[0].Reply.Text != "" || history[0].Reply.ReasoningSummary != "" {
					t.Fatal("stopped turn must retain only the user's input", history)
				}
				page := c.ok(object{"op": "botSnapshot", "runID": "one", "limit": 50})
				lines := page["botMessages"].([]any)
				if page["completed"] != true || page["botRun"] != nil || len(lines) != 1 || lines[0].(object)["text"] != "你好" || lines[0].(object)["role"] != "user" {
					t.Fatal("stopped turn not reflected in snapshot", page)
				}
			} else if len(history) != 0 {
				t.Fatal(history)
			}
			if calls.Load() != 1 {
				t.Fatal("provider calls", calls.Load())
			}
		})
	}
}

func TestBotStreamRouteHistoryAndFallback(t *testing.T) {
	h, _ := probeHost(t, false)
	var seen []int
	h.fallback = core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		seen = append(seen, len(r.Messages))
		return core.Reply{Text: `{"answer":"ok","action":"chat"}`}, nil
	})
	for i, route := range []string{"a", "a", "b", "b"} {
		h.fallbackID = route
		q := request{Op: "botStream", Text: route, Key: fmt.Sprint(i)}
		if i == 1 || i == 2 {
			q.Op = "bot"
		}
		var rows []object
		out, err := h.call(t.Context(), q, func(v object) error {
			rows = append(rows, v)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if q.Op == "botStream" {
			if len(rows) != 1 || rows[0]["kind"] != "bot.done" || rows[0]["text"] != "ok" {
				t.Fatal(rows)
			}
		} else if len(rows) > 0 || out["text"] != "ok" {
			t.Fatal(rows, out)
		}
	}
	if !slices.Equal(seen, []int{1, 3, 1, 3}) {
		t.Fatal("unexpected calls or history across routes", seen)
	}
}

func TestBotStreamHostCommands(t *testing.T) {
	h, c := probeHost(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	c.fail(object{"op": "botStream", "key": "no-model", "text": "你好"}, http.StatusConflict, "尚未配置模型")
	var workers atomic.Int32
	h.fallbackID = "local"
	h.fallback = core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		workers.Add(1)
		if r.Messages[len(r.Messages)-1].Text != "检查文件" {
			t.Error("unexpected model call")
		}
		return core.Reply{Text: "inspected"}, nil
	})
	space := c.ok(object{"op": "open", "root": t.TempDir(), "name": "alpha"})["id"].(string)
	command := func(text, workspace string) object {
		t.Helper()
		var frames []object
		_, err := h.call(ctx, request{Op: "botStream", Key: text, Text: text, WorkspaceID: workspace}, func(v object) error {
			frames = append(frames, v)
			return nil
		})
		if err != nil || len(frames) != 1 || frames[0]["kind"] != "bot.done" {
			t.Fatal(text, frames, err)
		}
		return frames[0]
	}
	dispatched := command("检查文件", space)
	cards := dispatched["items"].([]object)
	if len(cards) != 1 || cards[0]["runID"] == "" || cards[0]["owner"] != "bot" {
		t.Fatal(dispatched)
	}
	e, err := h.engine(ctx, space)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, cards[0]["runID"].(string)); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	if lease, err := e.Lease(ctx, cards[0]["taskID"].(string)); err != nil || lease.Mode != core.ReadOnly {
		t.Fatal(lease, err)
	}
	if owner := command("接手 01", "")["items"].([]object)[0]["owner"]; owner != "user" {
		t.Fatal(owner)
	}
	if blocked := command("给 01 追加 修改文件", ""); !strings.Contains(blocked["text"].(string), "已接手") {
		t.Fatal(blocked)
	}
	if owner := command("交还 01", "")["items"].([]object)[0]["owner"]; owner != "bot" {
		t.Fatal(owner)
	}
	deleted := command("删掉刚才的 01", "")["deleteIDs"].([]target)
	if len(deleted) != 1 || deleted[0].WorkspaceID != space || deleted[0].SessionID != cards[0]["sessionID"] {
		t.Fatal(deleted)
	}
	if _, err := e.Sessions().Get(ctx, deleted[0].SessionID); err != nil || workers.Load() != 1 {
		t.Fatal(err, workers.Load())
	}
}
