package hostexec

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestBackgroundCommand(t *testing.T) {
	if os.Getenv("QH_HOSTEXEC_TEST_CHILD") == "1" {
		hwnd, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow").Call()
		fmt.Fprintf(os.Stdout, "GetConsoleWindow=%d\n", hwnd)
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(os.Stderr, "diagnostic")
		os.Exit(23)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const run = "-test.run=^TestBackgroundCommand$"
	for name, cmd := range map[string]*exec.Cmd{
		"Command":        Command(exe, run),
		"CommandContext": CommandContext(t.Context(), exe, run),
	} {
		t.Run(name, func(t *testing.T) {
			// Never launch an unprotected process, even if the helper regresses.
			if a := cmd.SysProcAttr; a == nil || !a.HideWindow || a.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
				t.Fatalf("missing background flags: %+v", a)
			}
			cmd.Env = []string{"QH_HOSTEXEC_TEST_CHILD=1"}
			cmd.Stdin = strings.NewReader("input")
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 23 {
				t.Fatalf("want exit 23, got %v (stderr %q)", err, stderr.String())
			}
			if stdout.String() != "GetConsoleWindow=0\ninput" || stderr.String() != "diagnostic" {
				t.Fatalf("stdout %q, stderr %q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestBackgroundPreservesAttributes(t *testing.T) {
	cmd := &exec.Cmd{SysProcAttr: &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP, CmdLine: "existing"}}
	background(cmd)
	if a := cmd.SysProcAttr; !a.HideWindow || a.CreationFlags != windows.CREATE_NEW_PROCESS_GROUP|windows.CREATE_NO_WINDOW || a.CmdLine != "existing" {
		t.Fatalf("unexpected process attributes: %+v", a)
	}
}
