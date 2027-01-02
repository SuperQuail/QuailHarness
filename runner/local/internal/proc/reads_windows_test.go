package proc

import (
	"bytes"
	"github.com/superquail/quailharness/runner/local/internal/workspacelock"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestrictedReadBoundary(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"outside.txt", "workspace/inside.txt"} {
		if err := os.WriteFile(filepath.Join(parent, name), []byte("probe-data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range []string{`type ..\outside.txt`, `cmd.exe /d /v:on /c "set item=outside.txt& type ..\!item!"`, `cmd.exe /d /c type ..\outside.txt`, `type inside.txt`} {
		var output bytes.Buffer
		child, err := Start(Spec{Argv: []string{"cmd.exe", "/d", "/c", cmd}, Sandbox: true, Existing: true, Dir: root, Root: root, Stdout: &output})
		if err != nil {
			t.Fatal(err)
		}
		code, err := child.Wait()
		t.Logf("%s: exit=%d read=%t", cmd, code, strings.Contains(output.String(), "probe-data"))
		if strings.Contains(cmd, "inside") && (code != 0 || !strings.Contains(output.String(), "probe-data")) {
			t.Fatal("existing workspace file unavailable")
		}
		if err != nil || strings.Contains(cmd, "outside") && (code == 0 || strings.Contains(output.String(), "probe-data")) {
			t.Fatal("unexpected outside read", err)
		}
	}
}

func TestRestrictedTrustedDirectory(t *testing.T) {
	root, tools, cache := t.TempDir(), t.TempDir(), t.TempDir()
	sdk := filepath.Join(tools, "fixture.txt")
	other := filepath.Join(t.TempDir(), "other.txt")
	for _, f := range []string{sdk, other} {
		if err := os.WriteFile(f, []byte("allowed-data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	saved := sandboxDescriptor(t, sdk)
	sdkid, err := workspacelock.Identity(tools)
	if err != nil {
		t.Fatal(err)
	}
	cacheid, err := workspacelock.Identity(cache)
	if err != nil {
		t.Fatal(err)
	}
	grants := []DirectoryAccess{{Path: tools, Identity: sdkid}, {Path: cache, Identity: cacheid, Write: true}}
	run := func(cmd string, ok bool) {
		t.Helper()
		var out bytes.Buffer
		child, err := Start(Spec{Argv: []string{"cmd.exe", "/d", "/c", cmd}, Sandbox: true, Existing: true, Dir: root, Root: root, Trusted: grants, Stdout: &out})
		if err != nil {
			t.Fatal(err)
		}
		code, err := child.Wait()
		if err != nil || (code == 0) != ok || (!ok && strings.Contains(out.String(), "allowed-data")) {
			t.Fatalf("exit %d, %s: %s %v", code, cmd, out.String(), err)
		}
		if got := sandboxDescriptor(t, sdk); got != saved {
			t.Fatal("ACL changed after exit")
		}
	}
	run("type "+sdk, true)
	run("echo blocked >"+sdk, false)
	run("type "+other, false)
	run("echo stored >"+filepath.Join(cache, "out"), true)
	run("type "+filepath.Join(cache, "out"), true)
	grants = nil
	run("type "+sdk, false)
	if got, err := os.ReadFile(sdk); err != nil || string(got) != "allowed-data" {
		t.Fatal(string(got), err)
	}
}
