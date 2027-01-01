package workbench

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

func TestInspectFileSearch(t *testing.T) {
	h := cloneTestHost(t)
	h.mode = core.ReadOnly
	ctx, root := t.Context(), t.TempDir()
	write := func(name string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("private contents"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 150 {
		write(fmt.Sprintf("aa%03d.txt", i))
	}
	for i := range 30 {
		write(fmt.Sprintf("exactly-%02d.go", i))
	}
	for _, name := range []string{"README.md", "txt", "zzLast.txt", "z/sub/中文 笔记[2].md", "node_modules/zzLast.txt"} {
		write(name)
	}
	w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	p := probe{t: t, p: &endpoint{host: "127.0.0.1:4199", token: "test", call: h.call}}
	search := func(query string, count int, truncated bool) []any {
		t.Helper()
		out := p.ok(object{"op": "inspect", "workspaceID": w.ID, "action": "fileSearch", "text": query})
		items, ok := out["items"].([]any)
		if !ok || len(items) != count || (out["truncated"] == true) != truncated || len(out) > 2 {
			t.Fatalf("%q: %v", query, out)
		}
		return items
	}
	if got := search("", 30, true); got[0] != "README.md" {
		t.Fatal(got)
	}
	// 150 earlier .txt files also match. A late exact hit displaces them.
	if got := search("TXT", 30, true); got[0] != "txt" {
		t.Fatal(got)
	}
	if got := search("Zlst", 1, false); got[0] != "zzLast.txt" {
		t.Fatal(got)
	}
	if got := search("z/s/中 记[2]", 1, false); got[0] != "z/sub/中文 笔记[2].md" {
		t.Fatal(got)
	}
	search("private contents", 0, false)
	search("exactly", 30, false)
	search("aa1", 30, true)
	if got := search("aa10", 15, false); got[0] != "aa100.txt" || got[10] != "aa010.txt" {
		t.Fatal("contiguous and subsequence matches", got)
	}
	other, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	w = other
	search("", 0, false)
}

type searchRemote struct {
	policyRemote
	calls int
}

func (r *searchRemote) SearchFiles(_ context.Context, tc core.ToolContext, query string) (core.FileSearchResult, error) {
	r.calls++
	if tc.Root != r.root || tc.Mode != core.ReadOnly || tc.Workspace != (core.WorkspaceRef{}) || tc.ActionID != "" {
		return core.FileSearchResult{}, core.ErrDenied
	}
	if query == "fail" {
		return core.FileSearchResult{}, core.ErrOutcomeUnknown
	}
	return core.FileSearchResult{Items: []string{"../escape", "C:/absolute", "a\\b", "/absolute", "bad\nname", "远端/文件.md"}}, nil
}

func TestInspectFileSearchSSHGrant(t *testing.T) {
	ctx := t.Context()
	r := &searchRemote{policyRemote: policyRemote{root: "/srv/probe"}}
	dials := 0
	m, err := catalog.Open(ctx, catalog.Config{DataDir: t.TempDir(), Remote: func(context.Context, catalog.Workspace) (catalog.Remote, error) {
		dials++
		return r, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	w, err := m.OpenWorkspace(ctx, catalog.OpenInput{Host: "dev", Root: r.root, Access: core.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	h := &host{mode: core.ReadOnly, manager: m}
	q := request{Op: "inspect", WorkspaceID: w.ID, Action: "fileSearch"}
	if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) || r.calls != 0 {
		t.Fatal("disabled SSH", r.calls, err)
	}
	h.ssh = true
	out, err := h.call(ctx, q, nil)
	if err != nil || !slices.Equal(out["items"].([]string), []string{"远端/文件.md"}) {
		t.Fatal(out, err)
	}
	q.Text = "fail"
	if out, err = h.call(ctx, q, nil); !errors.Is(err, core.ErrOutcomeUnknown) || out != nil {
		t.Fatal("failed search returned data", out, err)
	}
	if err := m.Disconnect(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	q.Text = ""
	if out, err = h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) || out != nil || dials != 1 || r.calls != 2 {
		t.Fatal("offline search", dials, r.calls, out, err)
	}
}
