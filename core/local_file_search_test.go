package core

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func searchRoot(t *testing.T, files ...string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for _, file := range files {
		name := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("body-only-needle"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func TestFileSearchRanking(t *testing.T) {
	root := searchRoot(t, "aXbYc.txt", "abc/data.txt", "abc.go", "xabc.go", "deep/more/AbC", "docs/新 资料/笔记 [1]+.md", "docs/新资料/笔记 1.md")
	index, err := IndexLocalFiles(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string][]string{
		"aBc":              {"deep/more/AbC", "abc.go", "xabc.go", "aXbYc.txt", "abc/data.txt"},
		"d/m/AC":           {"deep/more/AbC"},
		`DEEP\MORE\abc`:    {"deep/more/AbC"},
		"新 料/笔 [1]+.MD":    {"docs/新 资料/笔记 [1]+.md"},
		"[":                {"docs/新 资料/笔记 [1]+.md"},
		"body-only-needle": {},
		"*":                {},
	} {
		out, err := index.Search(t.Context(), query)
		if err != nil || out.Truncated || out.Items == nil || !slices.Equal(out.Items, want) {
			t.Errorf("%q: got %+v, %v, want %v", query, out, err, want)
		}
	}
}

func TestFileSearchGlobProtection(t *testing.T) {
	root := searchRoot(t, "ok.go", "cmd/build/tool.go", "metadata", "nested/reserved/secret.go", ".git/config", "node_modules/pkg.js", "dist/noise", "pkg/go.mod", "pkg/vendor/noise", "pkg/.cache/noise")
	if err := root.Link("metadata", "alias"); err != nil {
		t.Log("hard links unavailable:", err)
	}
	if err := root.Symlink("nested/reserved", "redirect"); err != nil {
		t.Log("symlinks unavailable:", err)
	}
	index, err := IndexLocalFiles(t.Context(), root, "metadata", "nested/reserved")
	if err != nil {
		t.Fatal(err)
	}
	out, err := index.Search(t.Context(), "")
	if err != nil || out.Truncated || !slices.Equal(out.Items, []string{"ok.go", "pkg/go.mod", "cmd/build/tool.go"}) {
		t.Fatal(out, err)
	}
	// Neither a removed name nor a link substituted after indexing is usable.
	if err := root.Remove("ok.go"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("pkg/go.mod", "ok.go"); err != nil {
		t.Log("symlinks unavailable:", err)
	}
	if out, err = index.Search(t.Context(), "ok.go"); err != nil || len(out.Items) != 0 {
		t.Fatal(out, err)
	}
}

// Exercise link filtering even on hosts that cannot create OS symlinks.
func TestFileSearchDirectoryBudget(t *testing.T) {
	root := searchRoot(t)
	files := fstest.MapFS{
		"alias":   {Mode: fs.ModeSymlink, Data: []byte("visible")},
		"visible": {},
		"z":       {},
	}
	for _, limit := range []int{2, 3} {
		w := searchWalk{reader: localReader{root: root}}
		dirs := &fileIndexFS{FS: files, ctx: t.Context(), remaining: limit}
		var seen []string
		err := w.walk(t.Context(), dirs, "glob", ".", func(p string, d fs.DirEntry) error {
			seen = append(seen, p)
			return nil
		})
		if err != nil || dirs.truncated != (limit < 3) || !slices.Equal(seen, []string{"visible", "z"}[:limit-1]) {
			t.Fatal(limit, seen, dirs.truncated, err)
		}
	}
}

func TestFileSearchCancellationAndLimits(t *testing.T) {
	root := searchRoot(t, "one", "two")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	visited := 0
	w := searchWalk{reader: localReader{root: root}}
	err := w.walk(ctx, root.FS(), "glob", ".", func(string, fs.DirEntry) error {
		visited++
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || visited != 1 {
		t.Fatal(visited, err)
	}
	index, err := IndexLocalFiles(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := index.Search(ctx, "one"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := index.Search(t.Context(), strings.Repeat("a", MaxFileSearchQueryBytes+1)); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}
