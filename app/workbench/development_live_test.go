//go:build live

package workbench

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type toolRun struct {
	Output, State string
	Group         string    `json:"parallel_group"`
	Started       time.Time `json:"started_at"`
	Finished      time.Time `json:"finished_at"`
	Code          *int      `json:"exit_code"`
	Warning       string    `json:"checkpoint_error"`
}

// Run the same real commands as the workbench, including its durable
// per-call auto reviewer and continuation. Only the two models are scripted.
func TestLiveSystemCachesAndParallelGo(t *testing.T) {
	repo := os.Getenv("QH_LIVE_TOOL_ROOT")
	if repo == "" {
		t.Skip("requires the repository root and installed tools")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("npm_config_offline", "true")
	t.Setenv("npm_config_update_notifier", "false")
	var step, reviewCount atomic.Int32
	exported := make(chan []core.Message, 1)
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if step.Add(1) == 1 {
			var cs []core.ProposedCall
			for _, cmd := range []string{"build", "vet"} {
				args, _ := json.Marshal(map[string]any{"argv": []string{"go", cmd, "./..."}, "timeout_ms": 300000, "wait_ms": 300000})
				cs = append(cs, core.ProposedCall{CallID: cmd, Tool: core.ToolRef{Name: "exec_command"}, Args: args})
			}
			return core.Reply{Calls: cs}, nil
		}
		if len(req.Messages) < 2 {
			return core.Reply{}, fmt.Errorf("missing tool outputs")
		}
		exported <- req.Messages[len(req.Messages)-2:]
		return core.Reply{Text: "done"}, nil
	})
	reviewer := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		reviewCount.Add(1)
		return core.Reply{Text: `{"decision":"allow","risk":"low","reason":"Offline build and vet of the test repository."}`}, nil
	})
	m := manager(t, Config{DataDir: t.TempDir(), Engine: app.Config{Mode: core.AutoApprove, Model: model, Models: app.ModelMap{"review": reviewer}, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)}})
	main := register(t, m, OpenInput{Root: repo})
	other := register(t, m, OpenInput{Root: t.TempDir()})
	goHost, err := exec.CommandContext(ctx, "go", "env", "GOPATH", "GOMODCACHE", "GOCACHE").Output()
	check(t, err)
	npmArgs := []string{"npm", "config", "get", "cache"}
	if runtime.GOOS == "windows" {
		npmArgs = append([]string{"cmd.exe", "/d", "/c"}, npmArgs...)
	}
	npmHost, err := exec.CommandContext(ctx, npmArgs[0], npmArgs[1:]...).Output()
	check(t, err)
	normalized := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r", "")) }
	t.Logf("system Go: %q; npm: %q", normalized(string(goHost)), normalized(string(npmHost)))
	for i, w := range []Workspace{main, other} {
		r, err := m.Runner(ctx, w.ID)
		check(t, err)
		run := func(argv ...string) string {
			t.Helper()
			args, _ := json.Marshal(map[string]any{"argv": argv, "timeout_ms": 180000})
			d, _ := core.BuiltinTool("exec_command")
			data, err := r.Run(ctx, core.ToolContext{Mode: core.AutoApprove, Root: w.Root, Scope: w.ID, Call: core.ToolCall{Tool: d.Ref, Args: args}})
			check(t, err)
			var out toolRun
			check(t, json.Unmarshal(data, &out))
			if out.Code == nil || *out.Code != 0 || out.Warning != "" || strings.Contains(out.Output, "go: downloading") {
				t.Fatalf("%v failed: %.800s", argv, data)
			}
			return normalized(out.Output)
		}
		if run("go", "env", "GOPROXY") != "off" || run("npm", "config", "get", "offline") != "true" {
			t.Fatal("expected offline tool settings")
		}
		if got := run("go", "env", "GOPATH", "GOMODCACHE", "GOCACHE"); got != normalized(string(goHost)) {
			t.Fatalf("Go cache mismatch %q", got)
		}
		if got := run("npm", "config", "get", "cache"); got != normalized(string(npmHost)) {
			t.Fatalf("npm cache mismatch %q", got)
		}
		if !strings.Contains(run("npm", "cache", "ls", "clsx"), "clsx") {
			t.Fatal("existing npm dependency missing")
		}
		t.Logf("workspace %d: same Go and npm paths; existing npm package found offline", i+1)
		if i == 1 {
			for _, name := range []string{"go.mod", "go.sum"} {
				data, err := os.ReadFile(filepath.Join(repo, name))
				check(t, err)
				check(t, os.WriteFile(filepath.Join(w.Root, name), data, 0600))
			}
			check(t, os.WriteFile(filepath.Join(w.Root, "use.go"), []byte("package probe\nimport _ \"github.com/google/jsonschema-go/jsonschema\"\n"), 0600))
			run("go", "build", "./...")
			check(t, os.WriteFile(filepath.Join(w.Root, "package.json"), []byte(`{"name":"probe","private":true}`), 0600))
			run("npm", "install", "--offline", "--ignore-scripts", "--no-audit", "--no-fund", "clsx@2.1.1")
			if _, err := os.Stat(filepath.Join(w.Root, "node_modules", "clsx", "package.json")); err != nil {
				t.Fatal(err)
			}
			t.Log("fresh workspace: Go build and npm install succeeded offline")
		}
	}
	e := engine(t, m, main)
	_, err = e.Models().Bind(ctx, app.Binding{Purpose: app.PurposeApproval, ModelID: "review"})
	check(t, err)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: main.ID, Mode: core.AutoApprove})
	check(t, err)
	result, err := s.Chat(ctx, "Run go build ./... and go vet ./... concurrently.")
	check(t, err)
	if result.State != "Succeeded" || reviewCount.Load() != 2 {
		t.Fatalf("run state %s, reviews %d, reason %s", result.State, reviewCount.Load(), result.WaitReason)
	}
	var outputs []core.Message
	select {
	case outputs = <-exported:
	default:
		t.Fatal("missing continuation")
	}
	var calls [2]toolRun
	for i, cmd := range []string{"build", "vet"} {
		msg := outputs[i]
		if msg.Role != "tool" || len(msg.Parts) == 0 || msg.Parts[0].CallID != cmd {
			t.Fatalf("continuation lost order: %s", msg.Role)
		}
		check(t, json.Unmarshal([]byte(msg.Text), &calls[i]))
		c := calls[i]
		if c.Code == nil || *c.Code != 0 || c.Group == "" || c.Started.IsZero() || !c.Finished.After(c.Started) || c.Warning != "" || strings.Contains(c.Output, "go: downloading") {
			t.Fatalf("go %s: %.2000s", cmd, msg.Text)
		}
		t.Logf("go %s ./...: %s — %s, exit %d", cmd, c.Started.Format(time.RFC3339Nano), c.Finished.Format(time.RFC3339Nano), *c.Code)
	}
	start, finish := calls[0].Started, calls[0].Finished
	if calls[1].Started.After(start) {
		start = calls[1].Started
	}
	if calls[1].Finished.Before(finish) {
		finish = calls[1].Finished
	}
	if calls[0].Group != calls[1].Group || !finish.After(start) {
		t.Fatal("commands did not overlap")
	}
	t.Logf("overlap %v, reviews %d", finish.Sub(start), reviewCount.Load())
}
