package proc

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func helperArgs(mode string) []string {
	return []string{os.Args[0], "-test.run=^TestWindowsProcHelper$", "--", mode}
}

func TestWindowsProcHelper(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" {
		return
	}
	switch os.Args[3] {
	case "pipes":
		if n, err := io.Copy(io.Discard, os.Stdin); err != nil || n != 0 {
			os.Exit(2)
		}
		fmt.Print(os.Getenv("QUAIL_PROC_VALUE"), strings.Repeat("x", 256<<10))
		fmt.Fprint(os.Stderr, "stderr")
		os.Exit(37)
	case "tty":
		var mode uint32
		for i, f := range []*os.File{os.Stdin, os.Stdout} {
			if err := windows.GetConsoleMode(windows.Handle(f.Fd()), &mode); err != nil {
				fmt.Println(i, f.Fd(), err)
				os.Exit(30 + i)
			}
		}
		fmt.Println("ready")
		text, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			os.Exit(4)
		}
		fmt.Println("received-" + strings.TrimSpace(text))
		os.Exit(0)
	case "tree", "orphan":
		args := helperArgs("leaf")
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			panic(err)
		}
		fmt.Println(cmd.Process.Pid)
		if os.Args[3] == "orphan" {
			os.Exit(23)
		}
		time.Sleep(time.Minute)
	case "leaf":
		time.Sleep(time.Minute)
	}
}

func runWindowsHelper(t *testing.T, mode string, out, stderr io.Writer) Process {
	t.Helper()
	dir := t.TempDir()
	p, err := Start(Spec{Argv: helperArgs(mode), Root: dir, Dir: dir, Env: append(os.Environ(), "QUAIL_PROC_VALUE=测试"), Stdout: out, Stderr: stderr, TTY: mode == "tty"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Stop(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func waitWindowsHelper(t *testing.T, p Process, want int) {
	t.Helper()
	done := make(chan struct{})
	var code int
	var err error
	go func() { code, err = p.Wait(); close(done) }()
	select {
	case <-done:
		if err != nil || code != want {
			t.Fatalf("Wait = %d, %v, want %d", code, err, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("process did not exit")
	}
}

func TestWindowsProcessPipes(t *testing.T) {
	var out, stderr bytes.Buffer
	p := runWindowsHelper(t, "pipes", &out, &stderr)
	waitWindowsHelper(t, p, 37)
	if out.String() != "测试"+strings.Repeat("x", 256<<10) || stderr.String() != "stderr" {
		t.Fatalf("stdout length %d, stderr %q", out.Len(), stderr.String())
	}
}

type windowsProbe struct {
	bytes.Buffer
	signal chan string
	once   sync.Once
}

func (p *windowsProbe) Write(b []byte) (int, error) {
	n, err := p.Buffer.Write(b)
	if strings.Contains(p.String(), "ready") || bytes.Contains(b, []byte("\n")) {
		p.once.Do(func() { p.signal <- p.String() })
	}
	return n, err
}
func (p *windowsProbe) first(t *testing.T) string {
	t.Helper()
	select {
	case text := <-p.signal:
		return text
	case <-time.After(8 * time.Second):
		t.Fatal("no helper output")
		return ""
	}
}

func TestWindowsConPTY(t *testing.T) {
	out := &windowsProbe{signal: make(chan string, 1)}
	p := runWindowsHelper(t, "tty", out, nil)
	select {
	case <-out.signal:
	case <-p.(*process).done:
		code, err := p.Wait()
		t.Fatalf("early terminal exit %d %v output %q", code, err, out.String())
	case <-time.After(5 * time.Second):
		if err := p.Stop(); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("terminal timeout %q", out.String())
	}
	if _, err := p.Write([]byte("quail\r")); err != nil {
		t.Fatal(err)
	}
	waitWindowsHelper(t, p, 0)
	if !strings.Contains(out.String(), "received-quail") {
		t.Fatalf("unexpected terminal output %q", out.String())
	}
}

func TestWindowsConPTYStop(t *testing.T) {
	out := &windowsProbe{signal: make(chan string, 1)}
	p := runWindowsHelper(t, "tty", out, nil)
	out.first(t)
	written := make(chan struct{})
	go func() { defer close(written); _, _ = p.Write(bytes.Repeat([]byte("x"), 128<<10)) }()
	stopped := make(chan error, 1)
	go func() { stopped <- p.Stop() }()
	waitWindowsHelper(t, p, 1)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	select {
	case <-written:
	case <-time.After(2 * time.Second):
		t.Fatal("input write still pending")
	}
	if _, err := p.Write([]byte("x")); err == nil {
		t.Fatal("accepted input after Stop")
	}
}

func TestWindowsPowerShellOutput(t *testing.T) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	exe := system + `\WindowsPowerShell\v1.0\powershell.exe`
	if _, err := os.Stat(exe); os.IsNotExist(err) {
		t.Skip("Windows PowerShell unavailable")
	}
	var out bytes.Buffer
	root := t.TempDir()
	// A literal exercises PowerShell's output pipe without waiting for cmdlet
	// discovery in the minimal environment on Windows Server.
	p, err := Start(Spec{
		Argv: []string{exe, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "'shell-ok'"},
		Dir:  root, Root: root,
		Env:    []string{"SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + system},
		Stdout: &out, Stderr: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Stop()
	waitWindowsHelper(t, p, 0)
	if !strings.Contains(out.String(), "shell-ok") {
		t.Fatalf("unexpected PowerShell output %q", out.String())
	}
}

func TestWindowsCreateFailure(t *testing.T) {
	for _, tty := range []bool{false, true} {
		root := t.TempDir()
		p, err := Start(Spec{Argv: helperArgs("pipes"), Dir: root + `\missing`, Root: root, TTY: tty})
		if err == nil {
			p.Stop()
			t.Fatal("accepted missing working directory")
		}
	}
}

func TestWindowsJobTree(t *testing.T) {
	for _, mode := range []string{"tree", "orphan"} {
		t.Run(mode, func(t *testing.T) {
			out := &windowsProbe{signal: make(chan string, 1)}
			p := runWindowsHelper(t, mode, out, nil)
			pid, err := strconv.ParseUint(strings.TrimSpace(out.first(t)), 10, 32)
			if err != nil {
				t.Fatal(err)
			}
			child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
			if err != nil && (mode == "tree" || err != windows.ERROR_INVALID_PARAMETER) {
				t.Fatal(err)
			}
			if child != 0 {
				defer windows.CloseHandle(child)
			}
			if mode == "tree" {
				var wg sync.WaitGroup
				for range 4 {
					wg.Go(func() {
						if err := p.Stop(); err != nil {
							t.Error(err)
						}
					})
				}
				waitWindowsHelper(t, p, 1)
				wg.Wait()
			} else {
				waitWindowsHelper(t, p, 23)
			}
			if child != 0 {
				if status, err := windows.WaitForSingleObject(child, 0); err != nil || status != windows.WAIT_OBJECT_0 {
					t.Fatalf("child still running: %d, %v", status, err)
				}
			}
		})
	}
}
