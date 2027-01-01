package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/internal/settings"
)

// Chrome talks to the real loopback UI and stored provider. The upstream never
// supplies a final message. Superseded streams and explicit teardown must
// cancel their HTTP requests. Follow-ups must create independent streams.
func TestDesktopInteractionLive(t *testing.T) {
	if os.Getenv("QH_INTERACTION_LIVE") != "1" {
		t.Skip("set QH_INTERACTION_LIVE=1 with a desktop build and Chrome")
	}
	h, _ := probeHost(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	var cancels, titles, streams atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content any }
			Model    string            `json:"model"`
			Stream   bool              `json:"stream"`
			Tools    []json.RawMessage `json:"tools"`
		}
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			t.Error("unexpected provider request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Model == "title-only" && !req.Stream && len(req.Tools) == 0 {
			titles.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"本地流式验收"},"finish_reason":"stop"}]}`)
			return
		}
		if !req.Stream || (req.Model != "bot-chat" && req.Model != "workspace-chat" && req.Model != "workspace-next") {
			t.Error("model change or streaming request did not reach the provider")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		streams.Add(1)
		first := "项目正在输出"
		content := make([]string, len(req.Messages))
		for i, msg := range req.Messages {
			content[i] = fmt.Sprint(msg.Content)
		}
		history := strings.Join(content, "\n")
		if req.Model == "workspace-chat" || req.Model == "workspace-next" {
			const original = `只阅读当前仓库 @"Reference Sample.ts" 的类型`
			want := original
			if req.Model == "workspace-next" {
				want = "继续看类型"
			}
			if len(content) == 0 || content[len(content)-1] != want || strings.Count(history, original) != 1 || strings.Contains(history, "never include these bytes") {
				t.Error("follow-up lost the original file reference or inserted unexpected content")
			}
		}
		if req.Model == "workspace-next" {
			first = "新模型输出"
		}
		if req.Model == "bot-chat" {
			first = `{"action":"chat","answer":"全局正在输出`
			if len(req.Messages) > 0 {
				input := fmt.Sprint(req.Messages[len(req.Messages)-1].Content)
				switch {
				case strings.Contains(input, "再加一句适用场景"):
					if input != "再加一句适用场景" || strings.Count(history, "只说时间复杂度") != 1 || strings.Count(history, "介绍三种排序方法") != 1 || strings.Contains(history, "收到第一条新指令") {
						t.Error("stopped Bot turn lost user input or retained uncommitted output")
					}
					first = `{"action":"chat","answer":"收到第二条新指令`
				case strings.Contains(input, "只说时间复杂度"):
					first = `{"action":"chat","answer":"收到第一条新指令`
				}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, s := range []string{first, "，这条消息仍未完成"} {
			chunk, _ := json.Marshal(s)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", chunk)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				cancels.Add(1)
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
		select {
		case <-r.Context().Done():
			cancels.Add(1)
		case <-ctx.Done():
		case <-time.After(20 * time.Second):
			t.Error("upstream was not cancelled by Stop")
		}
	}))
	defer service.Close()
	doc := providerDocument("local", service.URL+"/v1", "bot-chat", "主模型")
	doc.Catalog.Providers[0].Models = append(doc.Catalog.Providers[0].Models,
		settings.Model{ID: "workspace-chat", Request: "workspace-chat", Name: "项目模型", Kind: settings.KindChat, Tools: true, Enabled: true},
		settings.Model{ID: "workspace-next", Request: "workspace-next", Name: "接续模型", Kind: settings.KindChat, Tools: true, Enabled: true},
		settings.Model{ID: "title-only", Request: "title-only", Name: "标题模型", Kind: settings.KindChat, Enabled: true})
	doc.Catalog.ToolModel = "title-only"
	if _, err := h.store().Save(0, doc, nil); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(t.TempDir(), "LocalProject")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "Reference Sample.ts"), []byte("never include these bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	h.pickDirectory = func() (string, error) { return folder, nil }
	launch := func(link string) error {
		defer cancel()
		data, _ := json.Marshal(object{"link": link})
		cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "tests", "desktop-interaction.cjs"))
		cmd.Stdin = bytes.NewReader(data)
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != "ok" {
			var phase int
			_, _ = fmt.Sscanf(string(out), "stage %d", &phase)
			t.Errorf("desktop interaction stopped at stage %d", phase)
			return errors.New("interaction failed")
		}
		return nil
	}
	if err := serve(ctx, filepath.Join("..", "..", "dist"), launch, h.call); err != nil {
		t.Fatal(err)
	}
	if streams.Load() != 5 || cancels.Load() != 5 || titles.Load() != 1 {
		t.Fatalf("streams %d cancellations %d titles %d", streams.Load(), cancels.Load(), titles.Load())
	}
}
