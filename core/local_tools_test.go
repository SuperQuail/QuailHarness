package core

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func localForTest(t *testing.T, root, name string, args any) (map[string]any, error) {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	data, err := localTool(t.Context(), root, ToolCall{Tool: builtinRefForTest(t, name), Args: b})
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out, nil
}

func TestLocalFileRevisions(t *testing.T) {
	type args = map[string]any
	root := t.TempDir()
	write := args{"path": "a", "content": "one\ntwo\n", "expected_version": "absent"}
	first, err := localForTest(t, root, "write_file", write)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := localForTest(t, root, "write_file", write); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	part, err := localForTest(t, root, "read_file", args{"path": "a", "start": 2})
	if err != nil || part["content"] != "two\n" || part["version"] != first["version"] {
		t.Fatal(err, part)
	}
	edit := args{"path": "a", "edits": []args{{"old": "two", "new": "three"}}, "baseline": part["version"]}
	second, err := localForTest(t, root, "edit_file", edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := localForTest(t, root, "edit_file", edit); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	patch := args{"patch": "*** Begin Patch\n*** Update File: a\n@@\n one\n-three\n+four\n*** End Patch", "baselines": args{"a": second["version"]}}
	if _, err := localForTest(t, root, "apply_patch", patch); err != nil {
		t.Fatal(err)
	}
	if _, err := localForTest(t, root, "move_path", args{"from": "a", "to": "b"}); err != nil {
		t.Fatal(err)
	}
	out, err := localForTest(t, root, "read_file", args{"path": "b"})
	if err != nil || out["content"] != "one\nfour\n" {
		t.Fatal(err, out)
	}
	if _, err := localForTest(t, root, "delete_path", args{"path": "b", "expected_version": out["version"]}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 0 {
		t.Fatal(err, files)
	}
}

func TestLocalPathsAndLinks(t *testing.T) {
	type args = map[string]any
	root, outside := t.TempDir(), t.TempDir()
	p := filepath.Join(outside, "secret")
	if err := os.WriteFile(p, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{p, "../secret", "foo/../secret", "f:stream"} {
		if _, err := localForTest(t, root, "read_file", args{"path": bad}); !errors.Is(err, ErrDenied) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err == nil {
		if _, err := localForTest(t, root, "read_file", args{"path": "link/secret"}); err == nil {
			t.Fatal("followed escaping link")
		}
		if _, err := localForTest(t, root, "write_file", args{"path": "link/out", "content": "bad", "expected_version": "absent"}); err == nil {
			t.Fatal("escaped workspace")
		}
	}
	if err := os.Link(p, filepath.Join(root, "hard")); err == nil {
		if _, err := localForTest(t, root, "write_file", args{"path": "hard", "content": "new", "expected_version": revision([]byte("keep"))}); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(p); err != nil || string(data) != "keep" {
			t.Fatal(err, string(data))
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := localTool(ctx, root, ToolCall{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestLocalSearchAndImages(t *testing.T) {
	type args = map[string]any
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("package a\nconst Timeout = 10\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, input := range map[string]args{"list_dir": {"path": ".", "depth": 1}, "glob": {"path": ".", "pattern": "**/*.go"}, "grep": {"path": "src", "pattern": "Timeout", "context": 1}} {
		out, err := localForTest(t, root, name, input)
		if err != nil || len(out["items"].([]any)) != 1 {
			t.Fatalf("%s: %v %v", name, err, out)
		}
	}
	f, err := os.Create(filepath.Join(root, "img.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := localForTest(t, root, "read_image", args{"path": "img.png", "region": []int{1, 1, 2, 3}})
	if err != nil || out["width"] != 2.0 || out["height"] != 3.0 {
		t.Fatal(err, out)
	}
}

func TestLocalNotebookAndPatchPreflight(t *testing.T) {
	type args = map[string]any
	root := t.TempDir()
	notebook := []byte(`{"cells":[{"id":"c1","source":"old"}],"metadata":{"id":123}}`)
	file := filepath.Join(root, "a.ipynb")
	if err := os.WriteFile(file, notebook, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := localForTest(t, root, "edit_notebook", args{"path": "a.ipynb", "cell_id": "c1", "action": "replace", "content": "new", "baseline": revision(notebook)}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(data), "new") || !strings.Contains(string(data), "123") {
		t.Fatal(err, string(data))
	}
	first := []byte("original")
	p := filepath.Join(root, "first")
	if err := os.WriteFile(p, first, 0600); err != nil {
		t.Fatal(err)
	}
	patch := args{"patch": "*** Begin Patch\n*** Update File: first\n@@\n-original\n+modified\n*** Update File: a.ipynb\n@@\n-bad\n+oops\n*** End Patch", "baselines": args{"first": revision(first), "a.ipynb": revision(data)}}
	if _, err := localForTest(t, root, "apply_patch", patch); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "original" {
		t.Fatal(err, string(b))
	}
}
