//go:build live

package workbench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

// Run only with installed local tools. A separate data directory keeps the
// desktop's real sessions, credentials and checkpoints out of this test.
func TestLiveDevelopmentTools(t *testing.T) {
	h, p := probeHost(t, true)
	ctx := t.Context()
	command := func(root string) func(*testing.T, map[string]any, string) {
		id := p.ok(object{"op": "open", "root": root, "name": "tool probe"})["id"].(string)
		r, err := h.manager.Runner(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return func(t *testing.T, args map[string]any, want string) {
			t.Helper()
			args["timeout_ms"] = 180000
			input, _ := json.Marshal(args)
			def, _ := core.BuiltinTool("exec_command")
			tc := core.ToolContext{Root: root, Mode: core.AutoApprove, Scope: id, ActionID: newID(), CallID: newID(),
				Call: core.ToolCall{Tool: def.Ref, Args: input}}
			raw, err := r.Run(ctx, tc)
			if err != nil {
				t.Fatalf("%v: %v", args, err)
			}
			var v struct {
				State, Output   string
				Code            *int   `json:"exit_code"`
				CheckpointError string `json:"checkpoint_error"`
			}
			if err := json.Unmarshal(raw, &v); err != nil || v.State != "Exited" || v.Code == nil || *v.Code != 0 ||
				!strings.Contains(v.Output, want) || v.CheckpointError != "" {
				t.Fatalf("%v: %v %.1200s", args, err, raw)
			}
			t.Logf("%v -> exit 0, %.300s", args, strings.TrimSpace(v.Output))
		}
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "simple_test.go"), []byte("package probe\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"name":"local-probe","version":"0.0.1","scripts":{"check":"node verify.js"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "verify.js"), []byte(`console.log("npm-script-ok", process.version)`), 0600); err != nil {
		t.Fatal(err)
	}
	run := command(root)
	argv := func(args ...string) map[string]any { return map[string]any{"argv": args} }
	t.Run("go", func(t *testing.T) { run(t, argv("go", "test", "simple_test.go"), "ok") })
	t.Run("npm", func(t *testing.T) { run(t, argv("npm", "run", "check"), "npm-script-ok") })
	if repo := os.Getenv("QH_LIVE_TOOL_ROOT"); repo != "" {
		run = command(repo)
		t.Run("go-version", func(t *testing.T) { run(t, argv("go", "version"), "go version") })
		t.Run("go-env", func(t *testing.T) { run(t, argv("go", "env", "GOVERSION", "GOPATH", "GOFLAGS"), "go1.") })
		t.Run("npm-version", func(t *testing.T) { run(t, argv("npm", "--version"), ".") })
		// Only opt in for this repository. The build replaces dist outputs.
		if os.Getenv("QH_LIVE_TOOL_BUILD") == "1" {
			t.Run("project-go", func(t *testing.T) { run(t, argv("go", "test", "./core/prompt"), "ok") })
			t.Run("project-build", func(t *testing.T) { run(t, argv("npm", "run", "build"), "vite") })
		}
		if runtime.GOOS == "windows" {
			t.Run("pwsh", func(t *testing.T) {
				run(t, map[string]any{"command": "Get-Command go -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source; go version", "shell": "pwsh"}, "go version")
			})
		}
	}
}
