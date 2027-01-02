package proc

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// Use synchronous Win32 I/O to test the kernel independently of Go's
// Winsock-dependent overlapped file initialization under restricted tokens.
func sandboxWrite(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.CREATE_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var n uint32
	return windows.WriteFile(h, []byte("ok"), &n, nil)
}

func TestSandboxChild(t *testing.T) {
	if len(os.Args) != 7 || os.Args[3] != "--sandbox-child" {
		return
	}
	root, outside, private := os.Args[4], os.Args[5], os.Args[6]
	if private == "" {
		private = os.Getenv("TEMP")
		if !strings.HasPrefix(filepath.Base(private), "quail-sandbox-") {
			t.Fatal("missing sandbox temp")
		}
	}
	if os.Getenv("TMP") != private || os.Getenv("TEMP") != private {
		t.Fatal("incorrect temporary directory")
	}
	for _, dir := range []string{root, private} {
		if err := sandboxWrite(filepath.Join(dir, "output")); err != nil {
			t.Fatalf("allowed write: %v", err)
		}
	}
	for _, name := range []string{"new", "existing"} {
		if err := sandboxWrite(filepath.Join(outside, name)); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Fatalf("outside write %s: %v", name, err)
		}
	}
	if err := os.Remove(filepath.Join(outside, "existing")); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("outside delete: %v", err)
	}
}

// Read the actual kernel descriptor. File security APIs may synthesize
// protected ACEs when a parent's inheritable ACL temporarily differs.
func sandboxDescriptor(t *testing.T, dir string) string {
	t.Helper()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

func TestSandboxWrites(t *testing.T) {
	base := t.TempDir()
	root, outside := filepath.Join(base, "work"), filepath.Join(base, "other")
	for _, dir := range []string{root, outside} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	existing := filepath.Join(outside, "existing")
	if err := os.WriteFile(existing, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	before := sandboxDescriptor(t, root)
	s := Spec{Sandbox: true, Root: root, Env: append(os.Environ(), "Tmp=unused", "temp=unused")}
	_, release, err := prepareSandbox(&s)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	first := sandboxDescriptor(t, root)
	token, cleanup, err := prepareSandbox(&s)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	both := sandboxDescriptor(t, root)
	release()
	second := sandboxDescriptor(t, root)
	if first == before || second == before || first == second || both == second {
		t.Fatalf("unexpected grants: %s -> %s -> %s -> %s", before, first, both, second)
	}
	private := strings.TrimPrefix(s.Env[len(s.Env)-1], "TMP=")
	cmd := exec.Command(os.Args[0], "-test.run=^TestSandboxChild$", "--", "--sandbox-child", root, outside, private)
	cmd.Dir, cmd.Env = outside, s.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CreationFlags: windows.DETACHED_PROCESS}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	for path, want := range map[string]string{existing: "before", filepath.Join(root, "output"): "ok", filepath.Join(private, "output"): "ok"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s: %q, %v", path, got, err)
		}
	}
	cleanup()
	if _, err := os.Stat(private); !os.IsNotExist(err) {
		t.Fatalf("temporary directory survived: %v", err)
	}
	if after := sandboxDescriptor(t, root); after != before {
		t.Fatalf("DACL changed: %s -> %s", before, after)
	}
}

func TestSandboxStart(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	before := sandboxDescriptor(t, root)
	if err := os.WriteFile(filepath.Join(outside, "existing"), []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	p, err := Start(Spec{
		Argv:    []string{os.Args[0], "-test.run=^TestSandboxChild$", "--", "--sandbox-child", root, outside, ""},
		Sandbox: true, Root: root, Dir: root, Stdout: &out, Stderr: &stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, err := p.Wait(); err != nil || code != 0 {
		t.Fatalf("Wait: %d, %v, %s %s", code, err, out.String(), stderr.String())
	}
	if got, err := os.ReadFile(filepath.Join(root, "output")); err != nil || string(got) != "ok" {
		t.Fatalf("workspace write: %q %v", got, err)
	}
	if after := sandboxDescriptor(t, root); after != before {
		t.Fatalf("DACL changed: %s -> %s", before, after)
	}
}

func TestSandboxGoChild(t *testing.T) {
	if len(os.Args) != 4 || os.Args[3] != "--sandbox-go" {
		return
	}
	err := os.WriteFile("ordinary", []byte("ordinary Go write"), 0600)
	if errors.Is(err, windows.WSANOTINITIALISED) {
		var data windows.WSAData
		startup := windows.WSAStartup(0x202, &data)
		if startup == nil {
			windows.WSACleanup()
		}
		if errors.Is(startup, windows.WSASYSCALLFAILURE) {
			// Report the precise unsupported case even if Go's stdout fails.
			os.Exit(93)
		}
		t.Fatalf("%v, WSAStartup: %v", err, startup)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestSandboxGoWrite(t *testing.T) {
	root := t.TempDir()
	var out, stderr bytes.Buffer
	p, err := Start(Spec{Argv: []string{os.Args[0], "-test.run=^TestSandboxGoChild$", "--", "--sandbox-go"}, Sandbox: true, Root: root, Dir: root, Stdout: &out, Stderr: &stderr})
	if err != nil {
		t.Fatal(err)
	}
	code, err := p.Wait()
	got, readErr := os.ReadFile(filepath.Join(root, "ordinary"))
	if err != nil || readErr != nil {
		t.Fatalf("Wait: %d %v, read: %v, output: %s %s", code, err, readErr, out.String(), stderr.String())
	}
	if code == 93 && len(got) == 0 {
		t.Skip("os.WriteFile failed with 10093 after creating an empty file, WSAStartup returned 10107")
	}
	if code != 0 || string(got) != "ordinary Go write" {
		t.Fatalf("exit %d, file %q, output: %s %s", code, got, out.String(), stderr.String())
	}
}

func TestSandboxCommand(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "work")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(base, "existing")
	if err := os.WriteFile(existing, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	before := sandboxDescriptor(t, root)
	run := func(command string, success bool) string {
		t.Helper()
		var out, stderr bytes.Buffer
		p, err := Start(Spec{
			Argv:    []string{"cmd.exe", "/d", "/c", command},
			Sandbox: true, Root: root, Dir: root, Stdout: &out, Stderr: &stderr,
		})
		if err != nil {
			t.Fatal(err)
		}
		if code, err := p.Wait(); err != nil || (code == 0) != success {
			t.Fatalf("%q: exit %d, %v, output: %s %s", command, code, err, out.String(), stderr.String())
		}
		return out.String()
	}
	const want = "package sample\r\n"
	if got := run(`(echo package sample)>sample.go && type sample.go`, true); got != want {
		t.Fatalf("type output: %q", got)
	}
	if got, err := os.ReadFile(filepath.Join(root, "sample.go")); err != nil || string(got) != want {
		t.Fatalf("workspace file: %q %v", got, err)
	}
	run(`echo changed>..\new`, false)
	if _, err := os.Lstat(filepath.Join(base, "new")); !os.IsNotExist(err) {
		t.Fatalf("outside create: %v", err)
	}
	for _, command := range []string{`echo changed>..\existing`, `del ..\existing`} {
		run(command, false)
		if got, err := os.ReadFile(existing); err != nil || string(got) != "before" {
			t.Fatalf("%q: outside file: %q %v", command, got, err)
		}
	}
	if after := sandboxDescriptor(t, root); after != before {
		t.Fatalf("DACL changed: %s -> %s", before, after)
	}
}

func TestSandboxConcurrent(t *testing.T) {
	root := t.TempDir()
	before := sandboxDescriptor(t, root)
	original := filepath.Join(root, "original")
	if err := os.WriteFile(original, nil, 0600); err != nil {
		t.Fatal(err)
	}
	fileACL := sandboxDescriptor(t, original)
	t.Run("overlap", func(t *testing.T) {
		for range 8 {
			t.Run("grant", func(t *testing.T) {
				t.Parallel()
				_, cleanup, err := prepareSandbox(&Spec{Sandbox: true, Root: root})
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				if got := sandboxDescriptor(t, original); got != fileACL {
					t.Errorf("existing descendant ACL changed: %s -> %s", fileACL, got)
				}
			})
		}
	})
	if after := sandboxDescriptor(t, root); after != before {
		t.Fatalf("concurrent grants leaked: %s -> %s", before, after)
	}
}

func TestSandboxRejectFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	before := sandboxDescriptor(t, file)
	token, cleanup, err := prepareSandbox(&Spec{Sandbox: true, Root: file})
	if cleanup != nil {
		cleanup()
	}
	if token != 0 || err == nil || sandboxDescriptor(t, file) != before {
		t.Fatal("invalid workspace was not rejected cleanly")
	}
}
