package workbench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/app/toolset"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

// Hold the first follow-up delta until Chrome sees the actual React preview.
// A slow directory scan or watch reconnect cannot race the final answer.
type liveModel struct {
	offline
	seen chan struct{}
}

func (m liveModel) Stream(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
	var input string
	var first, answer, failed int
	for _, msg := range req.Messages {
		if msg.Role == "user" {
			input = msg.Text
			if input == "前文验证" {
				first++
			}
			if input == "查目录后报错" {
				failed++
			}
		}
		if msg.Role == "assistant" && msg.Text == "首轮答复" {
			answer++
		}
	}
	switch input {
	case "前文验证":
		return core.Reply{Text: "首轮答复"}, nil
	case "查目录后报错":
		if req.Messages[len(req.Messages)-1].Role == "tool" {
			return core.Reply{}, errors.New("model provider HTTP 429: private failure detail")
		}
	case "继续":
		if first != 1 || answer != 1 || failed != 1 {
			return core.Reply{}, errors.New("continuation lost or duplicated earlier turns")
		}
		if emit != nil {
			if err := emit(core.Delta{Kind: "text", Text: "已收到之前的对话"}); err != nil {
				return core.Reply{}, err
			}
		}
		fallthrough
	case "等待删除确认":
		// Hold the request until a trusted delete action cancels it.
		select {
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		case <-time.After(30 * time.Second):
			return core.Reply{}, errors.New("delete did not cancel the request")
		}
	}
	follow := strings.Contains(input, "再列一次目录")
	if !follow || emit == nil {
		return m.offline.Stream(ctx, req, emit)
	}
	return m.offline.Stream(ctx, req, func(d core.Delta) error {
		if err := emit(d); err != nil {
			return err
		}
		if follow && d.Kind == "text" {
			follow = false
			select {
			case <-m.seen:
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(15 * time.Second):
				return errors.New("preview not observed")
			}
		}
		return nil
	})
}

// Build dist first, then QH_WORKBENCH_LIVE=1 go test -count=1 -run '^TestWorkbenchLive$' ./internal/workbench
func TestWorkbenchLive(t *testing.T) {
	if os.Getenv("QH_WORKBENCH_LIVE") != "1" {
		t.Skip("set QH_WORKBENCH_LIVE=1 for the offline Chrome integration test")
	}
	t.Setenv("QH_API_KEY", "")
	t.Setenv("QH_ENDPOINT", "")
	t.Setenv("QUAIL_LIVE_MAGPIE", "0")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	base := t.TempDir()
	var roots []string
	for _, name := range []string{"GitLive", "PlainLive"} {
		root := filepath.Join(base, name)
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name+".txt"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		roots = append(roots, root)
	}
	// Never inherit a repository, alternate index, hooks or template from the caller.
	git := exec.CommandContext(ctx, "git", "init", "--quiet", "--template=")
	git.Dir = roots[0]
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "GIT_") {
			git.Env = append(git.Env, v)
		}
	}
	git.Env = append(git.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=")
	if err := git.Run(); err != nil {
		t.Fatal("temporary git init failed")
	}
	dist := filepath.Join("..", "..", "dist")
	lm := liveModel{seen: make(chan struct{})}
	launch := func(link string) error {
		defer cancel()
		payload, err := json.Marshal(map[string]any{"link": link, "roots": roots})
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "tests", "qh-workbench-live.cjs"))
		cmd.Stdin = bytes.NewReader(payload)
		cmd.WaitDelay = 3 * time.Second
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		lines := bufio.NewScanner(pipe)
		out := ""
		if lines.Scan() {
			out = lines.Text()
		}
		observed := out == "partial"
		close(lm.seen)
		if observed && lines.Scan() {
			out = lines.Text()
		}
		if err := cmd.Wait(); err == nil && observed && out == "ok" {
			return nil
		}
		// Only fixed stage names may escape the subprocess.
		switch string(out) {
		case "startup", "desktop", "host", "open-plain", "open-git", "catalog", "bot-plain", "bot-git", "history-plain", "history-git",
			"takeover", "followup", "preview", "focus", "result", "direct-delete", "delete-running", "history-first", "history-failure",
			"history-continue", "history-stopped", "history-reload", "delete-stopped", "delete-check", "delete-reload":
			t.Errorf("Chrome failed at %s", out)
		default:
			t.Error("Chrome did not return a valid receipt")
		}
		return errors.New("browser failed")
	}
	// Use the real host and catalog, with the gated offline model injected.
	dir := filepath.Join(base, "state")
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	h := &host{mode: core.ReadOnly, label: "离线验收", demo: true, fallback: lm, fallbackID: "host"}
	var err error
	h.manager, err = catalog.Open(ctx, catalog.Config{DataDir: dir, Engine: app.Config{
		Model: lm, Mode: h.mode, Toolset: toolset.ReadOnly(), SessionDefaults: h.sessionDefaults,
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.manager.Close()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.setSettings(store)
	h.bot, err = bot.Open(ctx, bot.Config{DataDir: dir, Model: lm, Targets: h.targets, Engine: h.engine})
	if err != nil {
		t.Fatal(err)
	}
	defer h.bot.Close()
	if err := serve(ctx, dist, launch, h.call); err != nil {
		t.Fatalf("offline workbench failed (%T)", err)
	}
}
