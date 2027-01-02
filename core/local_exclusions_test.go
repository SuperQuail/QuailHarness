package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReservedLocalPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "nested", "reserved"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"nested/open.txt", "nested/reserved/private.txt", "metadata"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte("findme"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args map[string]any) (string, error) {
		t.Helper()
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		v, err := RunLocalToolExcept(t.Context(), root, nil, ToolCall{Tool: builtinRefForTest(t, name), Args: b}, "nested/reserved", "metadata")
		return string(v), err
	}
	for name, args := range map[string]map[string]any{
		"list_dir": {"path": ".", "depth": 4},
		"glob":     {"path": ".", "pattern": "**/*.txt"},
		"grep":     {"path": "nested", "pattern": "findme"},
	} {
		out, err := run(name, args)
		if err != nil || strings.Contains(out, "reserved") || strings.Contains(out, "private") || strings.Contains(out, "metadata") || !strings.Contains(out, "open.txt") {
			t.Fatalf("%s result %s, %v", name, out, err)
		}
	}
	for name, args := range map[string]map[string]any{
		"read_file":   {"path": "metadata"},
		"write_file":  {"path": "nested/./reserved/file.txt", "content": "x", "expected_version": "absent"},
		"list_dir":    {"path": "nested/reserved"},
		"grep":        {"path": "nested/reserved", "pattern": "findme"},
		"move_path":   {"from": "nested/open.txt", "to": "nested/reserved/open.txt"},
		"apply_patch": {"patch": "*** Begin Patch\n*** Update File: nested/reserved/private.txt\n@@\n-findme\n+changed\n*** End Patch", "baselines": map[string]string{"nested/reserved/private.txt": revision([]byte("findme"))}},
	} {
		if _, err := run(name, args); !errors.Is(err, ErrDenied) {
			t.Fatalf("expected denied for %s, got %v", name, err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "nested", "reserved"), filepath.Join(root, "alias")); err == nil {
		if _, err := run("read_file", map[string]any{"path": "alias/private.txt"}); !errors.Is(err, ErrDenied) {
			t.Fatalf("alias bypass: %v", err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "nested", "reserved", "private.txt")); err != nil || string(data) != "findme" {
		t.Fatalf("reserved content changed: %s, %v", data, err)
	}
}
