package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

// Exercise the complete UI/HTTP handoff with a private data directory and
// held model replies. No credentials, live provider or user sessions.
func TestAgentContinuationLive(t *testing.T) {
	if os.Getenv("QH_WORKBENCH_LIVE") != "1" {
		t.Skip("set QH_WORKBENCH_LIVE=1 with a desktop build and Chrome")
	}
	t.Setenv("QH_API_KEY", "")
	t.Setenv("QH_ENDPOINT", "")
	t.Setenv("QH_MODEL", "")
	t.Setenv("QUAIL_LIVE_MAGPIE", "0")
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	h, engine, workspaceID, next := subagentHost(t, ctx)
	h.demo = true
	h.fallback = core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: "offline"}, nil
	})
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.setSettings(store)
	h.bot, err = bot.Open(ctx, bot.Config{DataDir: dir, Model: h.fallback, Targets: h.targets, Engine: h.engine})
	if err != nil {
		t.Fatal(err)
	}
	defer h.bot.Close()
	s, err := engine.Sessions().Create(ctx, app.SessionConfig{Scope: workspaceID})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Send(ctx, "核对工具回执和运行状态")
	if err != nil {
		t.Fatal(err)
	}
	parent := next()
	const goal = "核对本次工具调用的错误回执"
	child, err := engine.Agents().Spawn(ctx, run.TaskID, app.SpawnOptions{Task: goal, Isolation: "read_only"})
	if err != nil {
		t.Fatal(err)
	}
	worker := next()
	// Keep the reply in flight until the browser has seen its cumulative
	// reasoning and explicitly stops it. A history-only UI cannot pass.
	worker.delta(t, core.Delta{Kind: "reasoning_summary", Text: "核对执行回执"})
	worker.delta(t, core.Delta{Kind: "reasoning_summary", Text: "与退出状态。"})
	// Only the fixed stage name is printed. The loopback token stays on stdin.
	stage := make(chan string, 1)
	start := func(link string) error {
		defer cancel()
		data, err := json.Marshal(object{"link": link, "sessionID": run.SessionID, "workspaceID": workspaceID, "childID": child.TaskID})
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "tests", "agent-continuation-live.cjs"))
		cmd.Stdin = bytes.NewReader(data)
		cmd.WaitDelay = 3 * time.Second
		out, err := cmd.Output()
		stage <- strings.TrimSpace(string(out))
		return err
	}
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, filepath.Join("..", "..", "dist"), start, h.call)
	}()

	select {
	case <-worker.ctx.Done():
	case <-ctx.Done():
	}
	if ctx.Err() == nil {
		parent.answer <- "draft"
		next().answer <- "主任务已完成。"
		if _, err := engine.Runs().Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		follow := next()
		m := follow.messages
		if len(m) == 0 || !strings.Contains(m[0].Text, goal) || m[len(m)-1].Text != "继续检查标准错误和退出码。" {
			t.Fatal("incorrect continuation context")
		}
		follow.delta(t, core.Delta{Kind: "reasoning_summary", ReasoningKind: "thinking", Text: "检查续聊后的错误输出。"})
		follow.answer <- "已核对标准错误和退出码，完整回执可以回读。"
	}
	select {
	case err := <-done:
		select {
		case name := <-stage:
			if err != nil || name != "ok" {
				t.Fatalf("agent browser failed at %s (%T)", name, err)
			}
		default:
			t.Fatal("browser did not return a stage")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("browser did not finish")
	}
}
