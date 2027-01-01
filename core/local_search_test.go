package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalGrepFileAndDirectory(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"src/sub/a.go", "src/sub/a_test.go", "src/sub/data.txt", "src/tmp/file.go", "node_modules/file.go"} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("before\nNeeDle\r\nafter\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{".", "src", "src/sub", "src/sub/a.go"} {
		args := map[string]any{"path": target, "pattern": "^needle$", "include": "*.go", "exclude": []string{"*_test.go", "tmp"}, "ignore_case": true, "context": 1}
		out, err := localForTest(t, root, "grep", args)
		if err != nil || len(out["items"].([]any)) != 1 || out["next"] != "" || out["truncated"] != false || out["incomplete"] != nil {
			t.Fatal(target, out, err)
		}
		hit := out["items"].([]any)[0].(map[string]any)
		if hit["path"] != "src/sub/a.go" || hit["line"] != 2.0 || hit["start"] != 1.0 || hit["content"] != "before\nNeeDle\r\nafter" {
			t.Fatal(target, hit)
		}
	}
	for _, args := range []map[string]any{
		{"pattern": "absent"},
		{"path": "src/sub/a.go", "pattern": "needle"},
		{"path": "src/sub/a.go", "pattern": "NeeDle", "exclude": []string{"src/sub/*.go"}},
		{"path": "src/sub/a.go", "pattern": "NeeDle", "include": "*.txt"},
	} {
		out, err := localForTest(t, root, "grep", args)
		if err != nil || len(out["items"].([]any)) != 0 || out["truncated"] != false || out["incomplete"] != nil || out["next"] != "" {
			t.Fatal(args, out, err)
		}
	}
	for _, name := range []string{"grep", "glob"} {
		for _, args := range []map[string]any{{"root": ".", "pattern": "a"}, {"path": "src"}, {"pattern": "["}, {"pattern": "a", "exclude": []string{"["}}, {"pattern": "a", "cursor": "-1"}} {
			if _, err := localForTest(t, root, name, args); !errors.Is(err, ErrInvalid) {
				t.Fatalf("%s %v: %v", name, args, err)
			}
		}
	}
	if _, err := localForTest(t, root, "glob", map[string]any{"path": "src/sub/a.go", "pattern": "*.go"}); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrDenied) {
		t.Fatal("file passed as a directory", err)
	}
	if _, err := localForTest(t, root, "grep", map[string]any{"path": "missing", "pattern": "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestLocalGrepFilePaginationAndScanLimits(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "many"), []byte(strings.Repeat("hit\n", 205)), 0600); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"path": "many", "pattern": "hit"}
	seen := 0
	for {
		out, err := localForTest(t, root, "grep", args)
		if err != nil || out["incomplete"] != nil || len(raw(out)) > maxSearchBytes {
			t.Fatal(err, out)
		}
		items := out["items"].([]any)
		if len(items) == 0 || len(items) > 100 {
			t.Fatal(len(items))
		}
		for _, item := range items {
			seen++
			if item.(map[string]any)["line"] != float64(seen) {
				t.Fatal("skipped or repeated hit", seen, item)
			}
		}
		if out["truncated"] != (out["next"] != "") {
			t.Fatal("invalid page status", out)
		}
		if out["next"] == "" {
			break
		}
		args["cursor"] = out["next"]
	}
	if seen != 205 {
		t.Fatal(seen)
	}
	for name, data := range map[string][]byte{"huge": make([]byte, MaxToolBytes+1), "binary": {0, 1, 2}} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := localForTest(t, root, "grep", map[string]any{"path": name, "pattern": "hit"})
		if err != nil || out["incomplete"] == nil || out["next"] != "" || len(out["items"].([]any)) != 0 {
			t.Fatal(name, err, out)
		}
	}
}

func TestLocalSearchCannotRevealReservedPaths(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "reserved"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	paths := []string{"../secret", "reserved", filepath.Join(outside, "secret")}
	if err := os.Link(filepath.Join(root, "reserved"), filepath.Join(root, "alias")); err == nil {
		paths = append(paths, "alias")
	} else {
		t.Log("hard links unavailable:", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "outside")); err == nil {
		paths = append(paths, "outside", "outside/secret")
	} else {
		t.Log("symbolic links unavailable:", err)
	}
	for _, name := range []string{"grep", "glob", "list_dir"} {
		args := map[string]any{}
		switch name {
		case "grep":
			args["pattern"] = "private"
		case "glob":
			args["pattern"] = "**"
		}
		run := func() (json.RawMessage, error) {
			return RunLocalToolExcept(t.Context(), root, nil, ToolCall{Tool: builtinRefForTest(t, name), Args: raw(args)}, "reserved")
		}
		if out, err := run(); err != nil || !bytes.Contains(out, []byte(`"items":[]`)) || bytes.Contains(out, []byte("private")) || bytes.Contains(out, []byte("reserved")) {
			t.Fatal(name, err, string(out))
		}
		for _, path := range paths {
			args["path"] = path
			if out, err := run(); !errors.Is(err, ErrDenied) || len(out) > 0 || strings.Contains(err.Error(), path) {
				t.Fatal(name, path, err, string(out))
			}
		}
	}
}

func TestLocalFileErrorMapping(t *testing.T) {
	for _, cause := range []error{fs.ErrNotExist, fs.ErrPermission, fs.ErrExist, ErrConflict} {
		unknown := errors.Join(cause, ErrOutcomeUnknown)
		if got := localToolError(unknown); got != unknown || !errors.Is(got, ErrOutcomeUnknown) || !errors.Is(got, cause) {
			t.Fatalf("lost uncertain outcome: %v", got)
		}
		detail := &FileToolError{Cause: cause, Code: "specific", Index: 1, Lines: []int{2}}
		if got := localToolError(detail); got != detail || !errors.Is(got, cause) {
			t.Fatalf("lost file detail: %v", got)
		}
	}
	root := t.TempDir()
	p := filepath.Join(root, "a")
	if err := os.WriteFile(p, []byte("a\r\na\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := localForTest(t, root, "write_file", map[string]any{"path": "a", "content": "x", "expected_version": "absent"})
	var detail *FileToolError
	if !errors.Is(err, ErrConflict) || !errors.As(err, &detail) || detail.Code != "file_changed" || detail.Path != "a" {
		t.Fatal("missing file_changed", err)
	}
	_, err = localForTest(t, root, "edit_file", map[string]any{"path": "a", "baseline": revision([]byte("a\r\na\n")), "edits": []any{map[string]any{"old": "a", "new": "b", "replace_all": true}}})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "b\r\nb\n" {
		t.Fatal(err, string(b))
	}
}
