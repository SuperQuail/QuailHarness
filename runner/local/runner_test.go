package local

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestChildProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" {
		return
	}
	switch os.Args[3] {
	case "exit":
		fmt.Fprint(os.Stderr, "failure")
		os.Exit(17)
	case "sleep":
		fmt.Print("ready")
		time.Sleep(time.Minute)
	case "slow":
		fmt.Print("start")
		time.Sleep(180 * time.Millisecond)
		fmt.Print("finish")
	case "tty":
		fmt.Println("ready")
		s, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		fmt.Print("received-" + strings.TrimSpace(s))
	case "big":
		fmt.Print("HEAD" + strings.Repeat("x", outputLimit+1) + "TAIL")
	default:
		cwd, _ := os.Getwd()
		fmt.Print(filepath.Base(cwd) + ":" + os.Getenv("LOCAL_TEST_SECRET"))
	}
	os.Exit(0)
}

func fixture(t *testing.T) (*Runner, core.ToolContext) {
	t.Helper()
	root := t.TempDir()
	r, err := New(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r, core.ToolContext{Root: root, Scope: "test", Mode: core.FullAccess, AllowBackground: true}
}

func tool(tc core.ToolContext, name string, m map[string]any) core.ToolContext {
	tc.Call.Tool.Name = name
	tc.Call.Args, _ = json.Marshal(m)
	return tc
}
func child(t *testing.T, tc core.ToolContext, mode string, m map[string]any) core.ToolContext {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if m == nil {
		m = map[string]any{}
	}
	m["argv"] = []string{exe, "-test.run=^TestChildProcess$", "--", mode}
	return tool(tc, "exec_command", m)
}

type response struct {
	State, Output, Stdout, Stderr string
	Code                          int    `json:"exit_code"`
	ID                            string `json:"job_id"`
	Ref                           string `json:"process_ref"`
	Cursor                        int64
	TimedOut                      bool `json:"timed_out"`
	Truncated                     bool
	Refs                          []string `json:"output_refs"`
}

func parse(t *testing.T, data []byte, err error) response {
	t.Helper()
	var v response
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}
func run(t *testing.T, r *Runner, tc core.ToolContext) response {
	t.Helper()
	data, err := r.Run(t.Context(), tc)
	return parse(t, data, err)
}
func (v response) control(tc core.ToolContext, name string) core.ToolContext {
	args := map[string]any{"job_id": v.ID, "process_ref": v.Ref}
	switch name {
	case "job_output":
		args["cursor"] = v.Cursor
		args["wait_ms"] = 2000
	case "job_input":
		args["chars"] = "hello\r"
	case "job_stop":
		args["reason"] = "test"
	}
	return tool(tc, name, args)
}
func (v response) wait(t *testing.T, r *Runner) response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	data, err := r.WaitJob(ctx, v.ID, v.Ref)
	return parse(t, data, err)
}

func TestCommand(t *testing.T) {
	r, tc := fixture(t)
	t.Setenv("LOCAL_TEST_SECRET", "secret")
	if err := os.Mkdir(filepath.Join(tc.Root, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	tc.AllowBackground = false
	v := run(t, r, child(t, tc, "cwd", map[string]any{"cwd": "child", "wait_ms": 0}))
	if v.State != "Exited" || v.Output != "child:" || v.ID != "" || v.Code != 0 {
		t.Fatal(v)
	}
	v = run(t, r, child(t, tc, "exit", nil))
	if v.State != "Exited" || v.Code != 17 || v.Output != "failure" || v.Stderr != "failure" || v.Stdout != "" {
		t.Fatal(v)
	}
	v = run(t, r, child(t, tc, "sleep", map[string]any{"timeout_ms": 100}))
	if v.State != "Stopped" || !v.TimedOut {
		t.Fatal(v)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	data, err := core.RunBuiltin(ctx, r, child(t, tc, "sleep", nil), false)
	v = parse(t, data, err)
	if v.State != "Stopped" || !v.TimedOut {
		t.Fatal(v)
	}
	shell, script := "sh", "printf shell-ok"
	if runtime.GOOS == "windows" {
		shell, script = "powershell", "Write-Output shell-ok"
	}
	v = run(t, r, tool(tc, "exec_command", map[string]any{"shell": shell, "command": script}))
	if v.Code != 0 || !strings.Contains(v.Output, "shell-ok") || !strings.Contains(v.Stdout, "shell-ok") {
		t.Fatal(v)
	}
	v = run(t, r, tool(tc, "exec_command", map[string]any{"shell": shell, "command": script + "; exit 42"}))
	if v.Code != 42 || !strings.Contains(v.Stdout, "shell-ok") {
		t.Fatal(v)
	}
}

func TestPromotionAndReceipts(t *testing.T) {
	r, tc := fixture(t)
	call := child(t, tc, "slow", map[string]any{"wait_ms": 5})
	call.ActionID = "A"
	call.CallID = "C"
	ctx, cancel := context.WithCancel(t.Context())
	data, err := r.Run(ctx, call)
	cancel()
	v := parse(t, data, err)
	if v.ID == "" || v.Ref == "" || v.ID == v.Ref || v.State != "Running" {
		t.Fatal(v)
	}
	if got := run(t, r, call); got.ID != v.ID {
		t.Fatal(got)
	}
	result, err := r.Reconcile(t.Context(), "A")
	if err != nil || result.CallID != "C" || result.ActionID != "A" || result.State != "Succeeded" || !bytes.Equal(result.Data, data) {
		t.Fatal(result, err)
	}
	call.CallID = "other"
	if _, err = r.Run(t.Context(), call); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err = r.Reconcile(t.Context(), "missing"); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	if done := v.wait(t, r); done.State != "Exited" || done.Output != "startfinish" {
		t.Fatal(done)
	}
	v.Cursor = 0
	page := run(t, r, v.control(tc, "job_output"))
	if page.Output != "startfinish" || page.Cursor != 11 {
		t.Fatal(page)
	}
	next := run(t, r, page.control(tc, "job_output"))
	if next.Output != "" || next.Cursor != 11 {
		t.Fatal(next)
	}
}

func TestControl(t *testing.T) {
	r, tc := fixture(t)
	v := run(t, r, child(t, tc, "sleep", map[string]any{"background": true}))
	other := tc
	other.Scope = "other"
	wrong := v
	wrong.Ref += "x"
	for _, call := range []core.ToolContext{v.control(other, "job_output"), wrong.control(tc, "job_stop"), v.control(tc, "job_input")} {
		if _, err := r.Run(t.Context(), call); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
	}
	stopped := run(t, r, v.control(tc, "job_stop"))
	if stopped.State != "StopRequested" && stopped.State != "Stopped" {
		t.Fatal(stopped)
	}
	if v.wait(t, r).State != "Stopped" {
		t.Fatal(v)
	}
	v = run(t, r, child(t, tc, "sleep", map[string]any{"background": true, "timeout_ms": 150}))
	if !v.wait(t, r).TimedOut {
		t.Fatal(v)
	}
	v = run(t, r, child(t, tc, "sleep", map[string]any{"background": true}))
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if v.wait(t, r).State != "Stopped" {
		t.Fatal(v)
	}
}

func TestTTY(t *testing.T) {
	r, tc := fixture(t)
	v := run(t, r, child(t, tc, "tty", map[string]any{"tty": true}))
	run(t, r, v.control(tc, "job_input"))
	done := v.wait(t, r)
	if done.Code != 0 || !strings.Contains(done.Output, "received-hello") {
		t.Fatal(done)
	}
}

func TestPathsAndPolicy(t *testing.T) {
	r, tc := fixture(t)
	cmd := child(t, tc, "cwd", nil)
	other := cmd
	other.Root = t.TempDir()
	workspace := cmd
	workspace.Workspace.NodeID = "remote"
	ro := cmd
	ro.Mode = core.ReadOnly
	ww := cmd
	ww.Mode = core.WorkspaceWrite
	ww.WorkspaceEscalated = true
	for _, call := range []core.ToolContext{other, workspace, ro, ww, child(t, tc, "cwd", map[string]any{"cwd": "../"})} {
		if _, err := r.Run(t.Context(), call); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(other.Root, filepath.Join(tc.Root, "link")); err == nil {
		if _, err = r.Run(t.Context(), child(t, tc, "cwd", map[string]any{"cwd": "link"})); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tc.Root, "a"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := r.Run(t.Context(), tool(ro, "read_file", map[string]any{"path": "a"}))
	if err != nil || !bytes.Contains(data, []byte("abc")) {
		t.Fatal(string(data), err)
	}
	if _, err = r.Run(t.Context(), tool(ro, "write_file", map[string]any{"path": "a", "content": "bad"})); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
}

func TestPublish(t *testing.T) {
	r, tc := fixture(t)
	var full bytes.Buffer
	tc.PublishOutput = func(name string, b []byte) (string, error) {
		if len(b) >= core.MaxToolBytes {
			return "", core.ErrLimit
		}
		full.Write(b)
		return name, nil
	}
	v := run(t, r, child(t, tc, "big", nil))
	if !v.Truncated || len(v.Refs) != 3 || !strings.HasPrefix(v.Output, "HEAD") || !strings.HasSuffix(v.Output, "TAIL") || full.String() != "HEAD"+strings.Repeat("x", outputLimit+1)+"TAIL" {
		t.Fatal(len(v.Output), v.Refs, full.Len())
	}
}
