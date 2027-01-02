package workbench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// liveReply is what the loopback provider answers. The browser waits for it,
// so a successful chat proves the configured provider served the real engine.
const liveReply = "本机模拟回复 · 设置已生效"

// The stand-in answers one chunk every liveChunkDelay, so the page has to show
// a growing prefix of the reply before it is complete.
const (
	liveChunkSize  = 4
	liveChunkDelay = 180 * time.Millisecond
)

// liveModels lists the importable catalog entries, in UI order. The service
// also advertises a recognition model that must stay out of this list.
var liveModels = []struct {
	ID   string
	Kind string
}{
	{ID: "qh-local-chat", Kind: "chat"},
	{ID: "text-embedding-3-small", Kind: "embedding"},
	{ID: "tts-1", Kind: "tts"},
}

// settingsStages are the only values the browser script may return besides
// "ok". Anything else is treated as a broken receipt, never as a stage name.
var settingsStages = map[string]bool{
	"settings": true, "templates": true, "empty-catalog": true, "prefs": true,
	"workspace": true, "sync": true, "open-project": true, "provider": true,
	"model-actions": true, "discover": true, "discover-known": true, "tool-call": true,
	"default-model": true, "kinds": true, "leak": true, "bot": true, "session": true,
	"reasoning": true, "permissions": true, "session-reasoning": true,
	"cancel": true, "conflict": true, "stale": true, "stale-reload": true,
	"reopen": true, "reopen-model": true, "reopen-leak": true, "reopen-bot": true,
}

// settingsProvider is a fictional OpenAI-compatible service on loopback. It
// never leaves 127.0.0.1 and refuses anything but the test credential.
type settingsProvider struct {
	server  *httptest.Server
	secret  string
	model   string
	mu      sync.Mutex
	listed  int
	chats   int
	streams int
	efforts []string
	faults  []string
}

func (p *settingsProvider) count(listed, streaming bool, effort string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if listed {
		p.listed++
		return
	}
	p.chats++
	if streaming {
		p.streams++
		p.efforts = append(p.efforts, effort)
	}
}
func (p *settingsProvider) fault(reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.faults) < 8 {
		p.faults = append(p.faults, reason)
	}
}
func (p *settingsProvider) counts() (listed, chats, streams int, faults []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.listed, p.chats, p.streams, append([]string(nil), p.faults...)
}
func (p *settingsProvider) url() string { return p.server.URL + "/v1" }

// catalog is the OpenAI-shaped listing the host discovers. Only the chat model
// declares capabilities; the other kinds come from the model names.
func (p *settingsProvider) catalog() string {
	out := `{"object":"list","data":[`
	for i, m := range liveModels {
		if i > 0 {
			out += ","
		}
		entry := object{"id": m.ID, "object": "model"}
		if m.Kind == "chat" {
			entry["tool_call"] = true
			entry["supported_reasoning_levels"] = []string{"none", "low", "high"}
			entry["context_length"] = 128000
			entry["max_output_tokens"] = 8192
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		out += string(encoded)
	}
	return out + `,{"id":"whisper-1","kind":"asr"}]}`
}

// standInModels describes the stand-in catalog to the browser so its
// expectations travel with the catalog the provider really serves.
func standInModels() []object {
	out := make([]object, 0, len(liveModels))
	for _, m := range liveModels {
		out = append(out, object{"id": m.ID, "kind": m.Kind})
	}
	return out
}

// The reply body is the bot protocol document when the global Bot asked, so
// both the Bot conversation and a session reply carry the same marker.
func (p *settingsProvider) answer(body string) string {
	if strings.Contains(body, `{\"action\":\"chat\"`) {
		encoded, err := json.Marshal(object{"action": "chat", "answer": liveReply})
		if err != nil {
			return liveReply
		}
		return string(encoded)
	}
	return liveReply
}
func (p *settingsProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != strings.TrimPrefix(p.server.URL, "http://") {
		p.fault("unexpected host")
		w.WriteHeader(403)
		return
	}
	if r.URL.RawQuery != "" {
		p.fault("query carried to provider")
		w.WriteHeader(400)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+p.secret {
		p.fault("credential rejected")
		w.WriteHeader(401)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		p.count(true, false, "")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, p.catalog())
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			p.fault("unreadable request")
			w.WriteHeader(400)
			return
		}
		reply := p.answer(string(body))
		var ask struct {
			Stream bool   `json:"stream"`
			Effort string `json:"reasoning_effort"`
		}
		if json.Unmarshal(body, &ask) != nil {
			p.fault("malformed request")
			w.WriteHeader(400)
			return
		}
		p.count(false, ask.Stream, ask.Effort)
		if !ask.Stream {
			w.Header().Set("Content-Type", "application/json")
			encoded, _ := json.Marshal(reply)
			fmt.Fprintf(w, `{"id":"local","choices":[{"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, encoded)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		runes := []rune(reply)
		for start := 0; start < len(runes); start += liveChunkSize {
			end := min(len(runes), start+liveChunkSize)
			encoded, _ := json.Marshal(string(runes[start:end]))
			fmt.Fprintf(w, "data: {\"id\":\"local\",\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", encoded)
			if flusher != nil {
				flusher.Flush()
			}
			if end < len(runes) {
				// Hold the next chunk so the page has to render this prefix.
				select {
				case <-r.Context().Done():
					return
				case <-time.After(liveChunkDelay):
				}
			}
		}
		io.WriteString(w, "data: {\"id\":\"local\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		io.WriteString(w, "data: {\"id\":\"local\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4}}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	default:
		p.fault("unexpected path")
		w.WriteHeader(404)
	}
}

func newSettingsProvider(t *testing.T) *settingsProvider {
	t.Helper()
	p := &settingsProvider{secret: "qh-local-" + strings.ToLower(rand.Text()), model: liveModels[0].ID}
	p.server = httptest.NewServer(p)
	t.Cleanup(p.server.Close)
	return p
}

// Build dist first (npm run build), then:
//
//	QH_SETTINGS_LIVE=1 go test -count=1 -run '^TestSettingsLive$' ./internal/workbench
//
// The regression drives Chrome headless against the real host, the real React
// settings window and a loopback provider. It needs no model account, never
// touches the network and never writes outside t.TempDir().
func TestSettingsLive(t *testing.T) {
	if os.Getenv("QH_SETTINGS_LIVE") != "1" {
		t.Skip("set QH_SETTINGS_LIVE=1 for the offline settings Chrome regression")
	}
	// A real credential from the caller's shell must never reach the host.
	t.Setenv("QH_API_KEY", "")
	t.Setenv("QH_MODEL", "")
	t.Setenv("QH_ENDPOINT", "")
	t.Setenv("QUAIL_LIVE_MAGPIE", "0")
	base := t.TempDir()
	name := "SettingsPlain"
	root := filepath.Join(base, name)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "settings.txt"), []byte(name), 0600); err != nil {
		t.Fatal(err)
	}
	dist := filepath.Join("..", "..", "dist")
	if _, err := os.Stat(filepath.Join(dist, "app.js")); err != nil {
		t.Skip("build the desktop bundle first: npm run build")
	}
	provider := newSettingsProvider(t)
	state := filepath.Join(base, "state")

	// One host per scenario. The second run reopens the same DataDir and must
	// read back everything the first run saved.
	run := func(scenario string) {
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
		defer cancel()
		failed := false
		launch := func(link string) error {
			defer cancel()
			stage, err := settingsBrowser(ctx, map[string]any{
				"scenario": scenario, "link": link, "root": root, "name": name,
				"provider": provider.url(), "model": provider.model, "models": standInModels(),
				"key": provider.secret, "reply": liveReply,
			})
			if err != nil {
				failed = true
				name, location, _ := strings.Cut(stage, " ")
				if settingsStages[name] {
					var line int
					_, _ = fmt.Sscanf(location, "%d", &line)
					t.Errorf("Chrome 在 %s 阶段失败，检查 settings-live.cjs 第 %d 行", name, line)
				} else {
					t.Error("Chrome 未返回有效回执")
				}
				return err
			}
			return nil
		}
		err := Serve(ctx, Options{
			DataDir: state, Dist: dist, DesktopPermissions: true, DisableModelsDev: true,
			Window: func(string, string) error { return nil },
		}, launch)
		if err != nil && !failed {
			t.Fatalf("%s: 真实宿主启动失败", scenario)
		}
		if failed {
			t.FailNow()
		}
	}
	run("first")
	listed, chats, streams, faults := provider.counts()
	if len(faults) > 0 {
		t.Fatalf("本机模拟服务收到无效请求：%s", strings.Join(faults, ", "))
	}
	if listed < 1 {
		t.Fatal("浏览器未通过宿主发现模型")
	}
	if chats < 2 || streams < 2 {
		t.Fatal("Bot 与新会话未使用已保存的提供商执行流式请求")
	}
	run("reopen")
	_, after, afterStreams, faults := provider.counts()
	if len(faults) > 0 {
		t.Fatalf("重开后本机模拟服务收到无效请求：%s", strings.Join(faults, ", "))
	}
	if after <= chats || afterStreams <= streams {
		t.Fatal("重开后新会话未使用已保存的提供商执行流式请求")
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if !slices.Equal(provider.efforts, []string{"high", "none", "high"}) {
		t.Fatal("全局默认、会话覆盖或重开后的思考等级未正确传给提供商")
	}
}

// settingsBrowser runs the browser script with the scenario on its stdin. The
// secret link and the fictional credential travel through the pipe only.
func settingsBrowser(ctx context.Context, payload map[string]any) (string, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "tests", "settings-live.cjs"))
	cmd.Stdin = bytes.NewReader(data)
	cmd.WaitDelay = 3 * time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	lines := bufio.NewScanner(pipe)
	out := ""
	if lines.Scan() {
		out = lines.Text()
	}
	if err := cmd.Wait(); err == nil && out == "ok" {
		return out, nil
	}
	if out == "ok" {
		out = ""
	}
	return out, errors.New("browser failed")
}
