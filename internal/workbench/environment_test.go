package workbench

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestEnvironmentSettingsAndLaunch(t *testing.T) {
	h, p := probeHost(t, true)
	root := t.TempDir()
	id := p.ok(object{"op": "open", "root": root, "name": "sandbox"})["id"].(string)
	ctx := t.Context()
	r, err := h.manager.Runner(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	rev := r.(*local.Runner).CommandRevision()
	s := h.store().Snapshot()
	cfg := s.Document.Preferences.Environment
	cfg.AutoDiscover = false
	cfg.Variables["BUILD_FLAVOR"] = "release"
	cfg.Snapshots = false
	cfg.ExtraPath = []string{t.TempDir()}
	p.ok(object{"op": "settingsSave", "document": s.Document, "version": s.Version})
	info := p.ok(object{"op": "inspectEnvironment"})
	raw, _ := json.Marshal(info)
	if len(info["tools"].([]any)) == 0 || len(info["paths"].([]any)) == 0 || strings.Contains(string(raw), "BUILD_FLAVOR") {
		t.Fatal("invalid environment projection")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(object{"argv": []string{exe, "-test.run=^TestEnvironmentChild$", "--", "environment-helper"}})
	def, _ := core.BuiltinTool("exec_command")
	tc := core.ToolContext{Root: root, Scope: id, Mode: core.AutoApprove, ActionID: newID(), CallID: newID(), Call: core.ToolCall{Tool: def.Ref, Args: input}}
	if _, err = r.Run(local.WithCommandRevision(ctx, rev), tc); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("stale approval dispatched: %v", err)
	}
	out, err := r.Run(ctx, tc)
	if err != nil || !strings.Contains(string(out), "env-release") || !strings.Contains(string(out), `"checkpoint_disabled":true`) {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(h.dataDir, "workspaces", id, "runner", "checkpoints")); err != nil {
		t.Fatal(err)
	}
}

func TestEnvironmentChild(t *testing.T) {
	if os.Args[len(os.Args)-1] != "environment-helper" {
		return
	}
	println("env-" + os.Getenv("BUILD_FLAVOR"))
}
