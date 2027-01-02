package core

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAutomaticReadScope(t *testing.T) {
	root := t.TempDir()
	call := ToolCall{Tool: builtinRefForTest(t, "read_file")}
	for _, p := range []string{
		"../other", "src/../main.go", "file:stream", ".env", "src/.Env.local", ".env. ",
		"src/.git/config", ".agents/worktrees/other/path", ".codex/config.toml", ".ssh/config",
		".aws/credentials", "src/credentials.json", "src/id_rsa", "src/private.KEY", "src/cert.pem",
		"secrets.yml", "service-account-prod.json", "CREDEN~1.JSO",
	} {
		call.Args = raw(map[string]string{"path": p})
		if AutomaticRead(call) {
			t.Errorf("unexpected candidate: %q", p)
		}
		if data, err := RunAutomaticRead(t.Context(), root, nil, call); len(data) > 0 || !errors.Is(err, ErrDenied) {
			t.Errorf("sensitive read %q: %s, %v", p, data, err)
		}
	}
	call.Args = raw(map[string]string{"path": "main.go"})
	if !AutomaticRead(call) {
		t.Fatal("ordinary code not eligible")
	}
	call.Tool.Version += "-other"
	if AutomaticRead(call) {
		t.Fatal("unrecognized version")
	}
	call = ToolCall{Tool: builtinRefForTest(t, "write_file"), Args: raw(map[string]string{
		"path": "main.go", "content": "write", "expected_version": "absent",
	})}
	if AutomaticRead(call) {
		t.Fatal("write eligible")
	}
	if _, err := RunAutomaticRead(t.Context(), root, nil, call); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "main.go")); !os.IsNotExist(err) {
		t.Fatal("automatic read wrote a file")
	}
}

func TestAutomaticReadDirectAndRecursive(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"src/main.go", "src/.env.local", ".ssh/config", "src/a.pem", ".git/config", "reserved/passwords"} {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("needle "+p), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "img.png"), buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	aliases := []string{"reserved/passwords"}
	if err := os.Link(filepath.Join(root, "src", ".env.local"), filepath.Join(root, "hard")); err == nil {
		aliases = append(aliases, "hard")
	} else {
		t.Log("hard links unavailable", err)
	}
	linkErr := os.Symlink(".ssh", filepath.Join(root, "alias"))
	if linkErr != nil && runtime.GOOS == "windows" {
		cmd := exec.CommandContext(t.Context(), "cmd.exe", "/d", "/c", "mklink", "/J", "alias", ".ssh")
		cmd.Dir = root
		linkErr = cmd.Run()
	}
	if linkErr == nil {
		aliases = append(aliases, "alias/config")
	} else {
		t.Log("symlink or junction unavailable", linkErr)
	}
	pin, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, args map[string]any) (string, error) {
		t.Helper()
		call := ToolCall{Tool: builtinRefForTest(t, name), Args: raw(args)}
		if !AutomaticRead(call) {
			t.Fatal("not eligible", name, args)
		}
		data, err := RunAutomaticRead(t.Context(), root, pin, call, "reserved")
		return string(data), err
	}
	if out, err := run("read_file", map[string]any{"path": "./src/main.go"}); err != nil || !strings.Contains(out, "needle") {
		t.Fatal(out, err)
	}
	if out, err := run("read_image", map[string]any{"path": "img.png"}); err != nil || !strings.Contains(out, "image/png") {
		t.Fatal(out, err)
	}
	for _, p := range aliases {
		for _, name := range []string{"read_file", "read_image", "grep"} {
			args := map[string]any{"path": p}
			if name == "grep" {
				args["pattern"] = "needle"
			}
			if out, err := run(name, args); !errors.Is(err, ErrDenied) || out != "" {
				t.Fatalf("alias %q via %s: %s %v", p, name, out, err)
			}
		}
	}
	for name, args := range map[string]map[string]any{
		"list_dir": {"path": ".", "depth": 4},
		"glob":     {"pattern": "**"},
		"grep":     {"pattern": "needle"},
	} {
		out, err := run(name, args)
		if err != nil || !strings.Contains(out, "src/main.go") {
			t.Fatal(name, out, err)
		}
		for _, blocked := range []string{".env", ".ssh", ".pem", ".git", "alias", "hard", "reserved", "passwords"} {
			if strings.Contains(out, blocked) {
				t.Fatalf("%s returned %q: %s", name, blocked, out)
			}
		}
	}
	// Explicitly reviewed reads keep the host's existing access semantics.
	call := ToolCall{Tool: builtinRefForTest(t, "read_file"), Args: raw(map[string]string{"path": "src/.env.local"})}
	if out, err := RunLocalTool(t.Context(), root, pin, call); err != nil || !bytes.Contains(out, []byte("needle")) {
		t.Fatal(string(out), err)
	}
}
