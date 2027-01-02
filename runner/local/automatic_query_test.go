package local

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestReviewedFileRecheckedAtProcessStart(t *testing.T) {
	r, tc := fixture(t)
	tc.Mode = core.AutoApprove
	path := filepath.Join(tc.Root, "check.cjs")
	if err := os.WriteFile(path, []byte("console.log(1)"), 0600); err != nil {
		t.Fatal(err)
	}
	def, _ := core.BuiltinTool("read_file")
	page, err := core.RunAutomaticRead(t.Context(), tc.Root, r.identity, core.ToolCall{Tool: def.Ref, Args: json.RawMessage(`{"path":"check.cjs"}`)})
	var read struct{ Version string }
	if err != nil || json.Unmarshal(page, &read) != nil || read.Version == "" {
		t.Fatal(string(page), err)
	}
	cmd := tool(tc, "exec_command", map[string]any{"argv": shellArgs("echo unexpected > should-not-exist")})
	var checked, started bool
	ctx := WithExecution(t.Context(), Execution{
		ReviewedFiles: map[string]string{"check.cjs": read.Version},
		BeforeStart: func() error {
			checked = true
			return os.WriteFile(path, []byte("console.log(2)"), 0600)
		},
		OnStarted: func() { started = true },
	})
	if _, err = r.Run(ctx, cmd); !errors.Is(err, core.ErrDenied) || !checked || started {
		t.Fatalf("changed script: beforeStart=%t started=%t err=%v", checked, started, err)
	}
	if _, err = os.Stat(filepath.Join(tc.Root, "should-not-exist")); !os.IsNotExist(err) {
		t.Fatal("queued command ran", err)
	}
}

func TestQueryRejectsChangedGitConfiguration(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows query rules")
	}
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	root := t.TempDir()
	dir := filepath.Join(root, ".git")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config")
	if err := os.WriteFile(config, []byte("[core]\nfilemode = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r := trackedRunner(t, Config{Root: root, TrustedPath: []string{filepath.Dir(bin)}})
	tc := tool(core.ToolContext{Root: root, Mode: core.AutoApprove}, "exec_command", map[string]any{"argv": []string{"git", "status", "--short"}})
	q := r.BindQuery(t.Context(), tc, "git")
	if q.Revision == "" {
		t.Fatal("eligible installed program and simple configuration were rejected")
	}
	var started, checked bool
	ctx := WithExecution(WithQuery(t.Context(), q), Execution{
		BeforeStart: func() error {
			checked = true
			return os.WriteFile(config, []byte("[core]\nfilemode = true\n"), 0600)
		},
		OnStarted: func() { started = true },
	})
	if _, err := r.Run(ctx, tc); !errors.Is(err, core.ErrDenied) || !checked || started {
		t.Fatalf("changed config: beforeStart=%t started=%t err=%v", checked, started, err)
	}
	if after := r.BindQuery(t.Context(), tc, "git"); after.Revision == "" || after == q {
		t.Fatal("Git configuration change did not invalidate revision")
	}
	if err := os.WriteFile(filepath.Join(dir, "commondir"), []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if after := r.BindQuery(t.Context(), tc, "git"); after.Revision != "" {
		t.Fatal("unexpected proof for indirect checkout")
	}
}

func TestPlainGitConfig(t *testing.T) {
	simple := "[core]\r\n\tfilemode = false\r\n[remote \"origin\"]\r\n\turl = https://example.org/repo\r\n[branch \"main\"]\r\n\tremote = origin\r\n"
	if !plainGitConfig(simple) {
		t.Fatal("simple checkout config rejected")
	}
	for _, extra := range []string{
		"[include]\npath = extras", "[includeIf \"gitdir:foo\"]\npath = extras",
		"[core]\nhooksPath = hooks", "[core]\nfsmonitor = tool", "[core]\nworktree = ..",
		"[diff \"example\"]\ntextconv = tool", "[filter \"example\"]\nclean = tool",
		"[core]\nignorecase = true\\\nnext", "[core]\nignorecase = true\x00",
	} {
		if plainGitConfig(simple+extra) || plainGitConfig(simple+strings.ToUpper(extra)) {
			t.Errorf("accepted unsupported config %q", extra)
		}
	}
}
