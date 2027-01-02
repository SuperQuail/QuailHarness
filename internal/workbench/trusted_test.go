package workbench

import (
	"encoding/json"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestTrustedDirectoryExplicitGlobalAndRevocable(t *testing.T) {
	ctx := t.Context()
	h, p := probeHost(t, true)
	dir := t.TempDir()
	path := filepath.Join(dir, "source.go")
	if err := os.WriteFile(path, []byte("package example"), 0600); err != nil {
		t.Fatal(err)
	}
	type fixture struct {
		r  *local.Runner
		tc core.ToolContext
	}
	var spaces []fixture
	for range 2 {
		root := t.TempDir()
		id := p.ok(object{"op": "open", "root": root, "name": "project"})["id"].(string)
		runner, err := h.manager.Runner(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := core.BuiltinTool("read_file")
		args, _ := json.Marshal(object{"path": path})
		spaces = append(spaces, fixture{runner.(*local.Runner), core.ToolContext{Root: root, Mode: core.WorkspaceWrite, Call: core.ToolCall{Tool: d.Ref, Args: args}}})
	}
	verify := func(trusted bool) {
		t.Helper()
		for _, w := range spaces {
			read, ok, err := w.r.PrepareRead(ctx, w.tc)
			if err != nil || !ok || read.Trusted != trusted {
				t.Fatal(read, ok, err)
			}
		}
	}
	verify(false)
	s := h.store().Snapshot()
	s.Document.Preferences.Environment.ExtraPath = []string{dir}
	p.ok(object{"op": "settingsSave", "version": s.Version, "document": s.Document})
	verify(false)
	s = h.store().Snapshot()
	s.Document.Preferences.Environment.Trusted = []local.TrustedDirectory{{Path: dir, Access: "read"}}
	q := object{"op": "settingsSave", "version": s.Version, "document": s.Document}
	p.fail(q, http.StatusForbidden, "未开放")
	q["decision"] = "trusted_directory"
	p.ok(q)
	verify(true)
	saved := h.store().Snapshot()
	if saved.Document.Preferences.Environment.Trusted[0].Identity == "" {
		t.Fatal("missing directory identity")
	}
	saved.Document.Preferences.Environment.Trusted = nil
	p.ok(object{"op": "settingsSave", "version": saved.Version, "document": saved.Document, "decision": "trusted_directory"})
	verify(false)
	saved = h.store().Snapshot()
	saved.Document.Preferences.Environment.Trusted = []local.TrustedDirectory{{Path: h.dataDir, Access: "write"}}
	p.fail(object{"op": "settingsSave", "version": saved.Version, "document": saved.Document, "decision": "trusted_directory"}, http.StatusBadRequest, "请选择")
}
