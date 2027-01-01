package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceAbsolutePaths(t *testing.T) {
	root := t.TempDir()
	for name, want := range map[string]string{root: ".", root + "/.": ".", root + "/src/x": "src/x", "./src/x": "src/x"} {
		if got, err := LocalFilePath(root, name); err != nil || got != want {
			t.Errorf("%q got %q %v", name, got, err)
		}
	}
	bad := []string{root + "-other/x", root + "/a/../x", "src/../x", root + "/x:stream", root + "/x\x00", `\\server\share\x`, `\\?\` + root, `\\.\NUL`, `C:relative`, "//server/share"}
	if runtime.GOOS == "windows" {
		if got, err := LocalFilePath(root, strings.ToUpper(filepath.ToSlash(root))+`/src\x`); err != nil || got != "src/x" {
			t.Fatal(got, err)
		}
		for _, part := range []string{"CON", "NUL.txt", "LPT1.log", "CONOUT$", "file.", "x ", `src\..\x`} {
			bad = append(bad, root+"/"+part)
		}
		bad = append(bad, `Z:\other`, `\rooted`)
	}
	for _, p := range bad {
		call := ToolCall{Tool: builtinRefForTest(t, "list_dir"), Args: raw(map[string]string{"path": p})}
		d, err := AuthorizeTool(t.Context(), ToolContext{Root: root, Mode: FullAccess, Call: call}, nil, nil)
		if err != nil || d.Verdict != "deny" {
			t.Errorf("%q: %+v %v", p, d, err)
		}
		if _, err = RunLocalTool(t.Context(), root, nil, call); !errors.Is(err, ErrDenied) {
			t.Errorf("%q: %v", p, err)
		}
	}
	call := ToolCall{Tool: builtinRefForTest(t, "list_dir"), Args: raw(map[string]string{"path": root})}
	if d, err := AuthorizeTool(t.Context(), ToolContext{Root: root, Mode: FullAccess, Call: call}, authorizationRunner(t), nil); err != nil || d.Verdict != "deny" {
		t.Fatal("remote runner", d, err)
	}
	if err := ValidateToolArgs(builtins["exec_command"].def, raw(map[string]string{"command": "unused", "shell": "sh", "cwd": root})); !errors.Is(err, ErrDenied) {
		t.Fatal("absolute cwd", err)
	}
}

func TestWorkspaceAbsolutePlan(t *testing.T) {
	root := t.TempDir()
	var v FileVersions
	if err := v.Bind("child", root, WorkspaceRef{ID: "copy", Version: "1"}, nil); err != nil {
		t.Fatal(err)
	}
	v.store(v.fileKey("src/note"), fileVersion{Version: "v1", Full: true})
	target := filepath.Join(root, "src", "note")
	if runtime.GOOS == "windows" {
		target = strings.ToUpper(target)
	}
	patch := "*** Begin Patch\r\n*** Update File: " + target + "\r\n@@\r\n-one\r\n+two\r\n*** End Patch"
	for name, args := range map[string]map[string]string{
		"apply_patch": {"patch_ref": "ref"},
		"move_path":   {"from": target, "to": filepath.Join(root, "other")},
		"write_file":  {"path": target, "content": "two"},
	} {
		def := builtins[name].def
		c := ProposedCall{CallID: "id", Tool: def.Ref, Args: raw(args)}
		plan, err := v.PlanTools([]ToolDef{ModelTool(def)}, []ProposedCall{c}, func(string) (string, error) { return patch, nil })
		if err != nil || plan.Feedback != nil {
			t.Fatal(name, err, plan)
		}
		call := plan.HostCall(plan.Calls[0])
		if err := ValidateToolArgs(def, call.Args); err != nil || call.Baseline != "v1" && !strings.Contains(string(call.Args), `"v1"`) || strings.Contains(string(call.Args), filepath.Base(root)+"/") {
			t.Fatal(name, string(call.Args), call.Baseline, err)
		}
	}
	for _, c := range []ToolCall{
		{Tool: builtins["list_dir"].def.Ref, Args: []byte(`{"path":"../other","path":"."}`)},
		{Tool: builtins["apply_patch"].def.Ref, Args: raw(map[string]any{"patch": patch, "baselines": map[string]string{"src/note": "v1", filepath.Join(root, "src", "note"): "v2"}})},
	} {
		if _, err := NormalizeLocalFileCall(root, c); err == nil {
			t.Fatalf("ambiguous call %s", c.Args)
		}
	}
}

func TestWorkspaceAbsoluteMutations(t *testing.T) {
	type args = map[string]any
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	run := func(name string, in args) args {
		t.Helper()
		out, err := localForTest(t, root, name, in)
		if err != nil {
			t.Fatal(name, err)
		}
		return out
	}
	create := args{"path": a, "content": "one\n", "expected_version": "absent"}
	unlock, err := lockLocalTargets(t.Context(), root, fileArgs{Path: "a"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = RunLocalTool(ctx, root, nil, ToolCall{Tool: builtinRefForTest(t, "write_file"), Args: raw(create)})
	unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("absolute write missed relative lock", err)
	}
	first := run("write_file", create)
	if first["path"] != "a" || run("read_file", args{"path": "a"})["version"] != first["version"] {
		t.Fatal(first)
	}
	edit := run("edit_file", args{"path": a, "baseline": first["version"], "edits": []args{{"old": "one", "new": "two"}}})
	patch := args{"patch": "*** Begin Patch\n*** Update File: " + a + "\n@@\n-two\n+three\n*** End Patch", "baselines": args{a: edit["version"]}}
	call := ToolCall{Tool: builtinRefForTest(t, "apply_patch"), Args: raw(patch)}
	if _, err := RunLocalToolExcept(t.Context(), root, nil, call, "a"); !errors.Is(err, ErrDenied) {
		t.Fatal("reserved patch", err)
	}
	run("apply_patch", patch)
	run("move_path", args{"from": a, "to": b})
	out := run("read_file", args{"path": b})
	if out["content"] != "three\n" || out["path"] != "b" {
		t.Fatal(out)
	}
	if _, err := localForTest(t, root, "delete_path", args{"path": b, "expected_version": first["version"]}); !errors.Is(err, ErrConflict) {
		t.Fatal("stale version", err)
	}
	run("delete_path", args{"path": b, "expected_version": out["version"]})
	if _, err := os.Stat(b); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
