package workbench

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestProvider(t *testing.T) {
	secret := rand.Text()
	t.Setenv("QH_MODEL", "test-model")
	t.Setenv("QH_API_KEY", secret)
	t.Setenv("QH_ENDPOINT", "https://provider.invalid/v1")
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	http.DefaultTransport = testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+secret {
			t.Fatal("bad provider request")
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), secret) {
			t.Fatal("key in model request")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))}, nil
	})
	m, _, label, err := model(false)
	if err != nil || label != "test-model" {
		t.Fatal("provider config")
	}
	r, err := m.Generate(t.Context(), core.Request{Messages: []core.Message{{Role: "user", Text: "hello"}}})
	if err != nil || r.Text != "ok" {
		t.Fatal("provider reply")
	}
}

type terminalRunner struct {
	actions []string
	shell   string
}

func (r *terminalRunner) CheckWorkspaceCommand(context.Context, core.ToolContext) (core.Decision, error) {
	return core.Decision{Verdict: "allow"}, nil
}
func (r *terminalRunner) Run(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if tc.Mode != core.WorkspaceWrite || tc.WorkspaceEscalated || tc.ActionID == "" || tc.Root != "/workspace" {
		return nil, core.ErrDenied
	}
	r.actions = append(r.actions, tc.ActionID)
	if tc.Call.Tool.Name == "exec_command" {
		var input struct{ Shell string }
		_ = json.Unmarshal(tc.Call.Args, &input)
		r.shell = input.Shell
		return json.RawMessage(`{"job_id":"job","process_ref":"private","state":"Running","cursor":4}`), nil
	}
	var args object
	_ = json.Unmarshal(tc.Call.Args, &args)
	if args["process_ref"] != "private" || args["cursor"] != float64(4) {
		return nil, core.ErrInvalid
	}
	return json.RawMessage(`{"job_id":"job","state":"Exited","skipped_bytes":7,"output":"tail","cursor":15}`), nil
}
func TestWindowsShellTerminal(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"Git/bin/bash.exe", "PowerShell/7/pwsh.exe", "System32/wsl.exe"} {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ProgramFiles", dir)
	t.Setenv("SystemRoot", dir)
	h := host{settings: store}
	r := &terminalRunner{}
	tc := core.ToolContext{Root: "/workspace", Scope: "terminal/a"}
	run := func(windows bool) error {
		q := request{Action: "start", WorkspaceID: "a", Text: "echo ok", Key: rand.Text()}
		_, err := h.terminal(t.Context(), q, r, tc, windows)
		return err
	}
	if err = run(true); err != nil || r.shell != "git-bash" {
		t.Fatal(r.shell, err)
	}
	doc := settings.DefaultDocument()
	doc.Preferences.WindowsShell = "powershell"
	if _, err = store.Save(0, doc, nil); err != nil {
		t.Fatal(err)
	}
	if err = run(true); err != nil || r.shell != "pwsh" {
		t.Fatal(r.shell, err)
	}
	doc.Preferences.WindowsShell = "wsl"
	if _, err = store.Save(1, doc, nil); err != nil {
		t.Fatal(err)
	}
	if err = run(true); err != errWSLTerminal || len(r.actions) != 2 {
		t.Fatal(err, r.actions)
	}
	if err = run(false); err != nil || r.shell != "sh" {
		t.Fatal(r.shell, err)
	}
}

func TestTerminalBinding(t *testing.T) {
	h := host{}
	r := &terminalRunner{}
	tc := core.ToolContext{Root: "/workspace", Scope: "terminal/a", ActionID: rand.Text()}
	q := request{Action: "start", WorkspaceID: "a", Text: "echo ok", Key: "k"}
	for range 2 {
		if _, err := h.terminal(t.Context(), q, r, tc, false); err != nil {
			t.Fatal(err)
		}
	}
	if r.actions[0] != r.actions[1] {
		t.Fatal("unstable action ID")
	}
	q = request{Action: "output", WorkspaceID: "b", JobID: "job"}
	if _, err := h.terminal(t.Context(), q, r, tc, false); err == nil {
		t.Fatal("cross-target output")
	}
	q.WorkspaceID = "a"
	out, err := h.terminal(t.Context(), q, r, tc, false)
	if err != nil || !strings.Contains(out["text"].(string), "7 字节") || r.actions[2] == r.actions[0] {
		t.Fatal("lost output gap")
	}
}
