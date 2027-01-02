package main

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/superquail/quailharness/internal/desktop/update"
	"github.com/superquail/quailharness/internal/native"
	"github.com/superquail/quailharness/internal/workbench"
)

// The release build stamps this and the EXE resource from the same value.
// go run, tests and unversioned builds must not access the release service.
var desktopVersion string

const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\QuailHarness`

func installedDesktop(exe, location string) bool {
	return filepath.IsAbs(location) && strings.EqualFold(filepath.Clean(exe), filepath.Join(location, "QuailHarness.exe"))
}

func registered(exe string) bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, uninstallKey, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return false
	}
	defer key.Close()
	dir, _, err := key.GetStringValue("InstallLocation")
	return err == nil && installedDesktop(exe, dir)
}

func updatesEnabled(o *workbench.Options) bool {
	return !o.Demo && !o.DisableModelsDev && o.Assets != nil && desktopVersion != "" &&
		runtime.GOARCH == "amd64" && os.Getenv("QH_UI_TRANSIENT") != "1"
}

func enableUpdates(ctx context.Context, o *workbench.Options, shell *native.Shell) func() {
	if !updatesEnabled(o) {
		return func() {}
	}
	exe, err := os.Executable()
	if err != nil || !registered(exe) {
		return func() {}
	}
	u := update.New(desktopVersion, shell.PublishUpdate, func(ctx context.Context, installer, digest string) error {
		return shell.ExitForUpdate(ctx, func() error {
			return handoff(exe, installer, digest)
		})
	})
	o.DownloadUpdate = func(key string) error {
		if !shell.AllowUpdate(key) {
			return native.ErrInvalid
		}
		return u.Download()
	}
	life, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		u.Run(life)
	}()
	return func() { cancel(); <-done }
}

// The fixed script uses .NET process APIs, never the shell to interpret paths
// or arguments. It waits on this process and starts the same NSIS /S flow as
// tests/installer-windows.ps1. A successful start alone is not a ready signal.
//
//go:embed update.ps1
var updateScript string

func updateCommand(exe, installer, digest string, args []string) (*exec.Cmd, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	escaped := make([]string, len(args))
	for i, arg := range args {
		escaped[i] = windows.EscapeArg(arg)
	}
	cmd := exec.Command(filepath.Join(system, `WindowsPowerShell\v1.0\powershell.exe`),
		"-NoLogo", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", updateScript)
	cmd.Dir = system
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = append(os.Environ(),
		"QH_UPDATE_PID="+strconv.Itoa(os.Getpid()), "QH_UPDATE_APP="+exe,
		"QH_UPDATE_SETUP="+installer, "QH_UPDATE_HASH="+digest,
		"QH_UPDATE_CWD="+cwd, "QH_UPDATE_ARGS="+strings.Join(escaped, " "))
	return cmd, nil
}

func handoff(exe, installer, digest string) error {
	cmd, err := updateCommand(exe, installer, digest, os.Args[1:])
	if err != nil {
		return err
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer pipe.Close()
	if err := cmd.Start(); err != nil {
		return err
	}
	timer := time.AfterFunc(20*time.Second, func() { pipe.Close() })
	defer timer.Stop()
	var ready [1]byte
	if _, err := io.ReadFull(pipe, ready[:]); err != nil || ready[0] != '1' {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return errors.New("无法启动更新程序")
	}
	// Waiting here would deadlock. The helper already owns a process handle.
	_ = cmd.Process.Release()
	return nil
}
