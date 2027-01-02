package main

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/superquail/quailharness/internal/workbench"
)

func TestUpdaterRequiresInstalledOnlineDesktop(t *testing.T) {
	old := desktopVersion
	t.Cleanup(func() { desktopVersion = old })
	t.Setenv("QH_UI_TRANSIENT", "")
	o := &workbench.Options{Assets: os.DirFS(".")}
	desktopVersion = ""
	if updatesEnabled(o) {
		t.Fatal("unversioned binary")
	}
	desktopVersion = "1.2.3"
	if updatesEnabled(o) != (runtime.GOARCH == "amd64") {
		t.Fatal("unexpected architecture gate")
	}
	o.Demo = true
	if updatesEnabled(o) {
		t.Fatal("demo must be offline")
	}
	o.Demo = false
	o.DisableModelsDev = true
	if updatesEnabled(o) {
		t.Fatal("isolated host")
	}
	o.DisableModelsDev = false
	t.Setenv("QH_UI_TRANSIENT", "1")
	if updatesEnabled(o) {
		t.Fatal("offline UI test")
	}
	t.Setenv("QH_UI_TRANSIENT", "")
	o.Assets = nil
	if updatesEnabled(o) {
		t.Fatal("unbundled UI")
	}
	const dir = `C:\Users\test\My Apps\QuailHarness`
	if !installedDesktop(dir+`\QuailHarness.exe`, strings.ToLower(dir)) ||
		installedDesktop(dir+`\other.exe`, dir) || installedDesktop(`D:\QuailHarness.exe`, dir) ||
		installedDesktop("QuailHarness.exe", "") {
		t.Fatal("installation identity")
	}
}

func TestUpdateCommandKeepsInputOutOfScript(t *testing.T) {
	const app = `C:\User Files\Quail's & App\QuailHarness.exe`
	const setup = `C:\Temp\packages [1]\setup.exe`
	args := []string{"-data", `C:\Data files\user's $(echo hello)&\`, "-webview-data", `D:\名字\profile`, "-no-ssh", "-read-only"}
	cmd, err := updateCommand(app, setup, "expectedDigest", args)
	if err != nil {
		t.Fatal(err)
	}
	system, _ := windows.GetSystemDirectory()
	if cmd.Path != filepath.Join(system, `WindowsPowerShell\v1.0\powershell.exe`) ||
		cmd.Dir != system || cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow ||
		!reflect.DeepEqual(cmd.Args[1:], []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", updateScript}) {
		t.Fatal("unexpected helper executable or flags")
	}
	env := map[string]string{}
	for _, entry := range cmd.Env {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	got, err := windows.DecomposeCommandLine("app.exe " + env["QH_UPDATE_ARGS"])
	if err != nil || len(got) == 0 || !reflect.DeepEqual(got[1:], args) || env["QH_UPDATE_APP"] != app ||
		env["QH_UPDATE_SETUP"] != setup || env["QH_UPDATE_HASH"] != "expectedDigest" || env["QH_UPDATE_PID"] == "" {
		t.Fatal("handoff corrupted arguments", got, err)
	}
	for _, s := range []string{app, setup, args[1], "expectedDigest"} {
		if strings.Contains(updateScript, s) {
			t.Fatal("data interpolated into PowerShell source")
		}
	}
	last := -1
	for _, step := range []string{"ComputeHash", "InstallLocation", "WriteByte(49)", "$parent.WaitForExit", "Start($install)", "$process.WaitForExit", "$process.ExitCode", "Start($restart)"} {
		at := strings.Index(updateScript, step)
		if at <= last {
			t.Fatal("missing or out of order", step)
		}
		last = at
	}
	if !strings.Contains(updateScript, "::new($setup, '/S')") || strings.Contains(updateScript, "/D=") {
		t.Fatal("the registered installation owns the target directory")
	}
}
