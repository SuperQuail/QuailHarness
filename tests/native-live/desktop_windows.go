package main

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user     = windows.NewLazySystemDLL("user32.dll")
	tcpTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")
	job      windows.Handle
	proc     windows.ProcessInformation
	desktop  uintptr
	root     string
)

func wide(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	check(err == nil)
	return p
}

func privateVars() []string {
	system := os.Getenv("SystemRoot")
	check(filepath.IsAbs(system))
	searchPath := filepath.Join(system, "System32")
	if gitBin != "" {
		searchPath += ";" + gitBin
	}
	return []string{
		"APPDATA=" + root, "HOME=" + root, "LOCALAPPDATA=" + root,
		"PATH=" + searchPath, "SystemRoot=" + system,
		"TEMP=" + root, "TMP=" + root, "USERPROFILE=" + root,
		// Best effort only. Wails v3.1.0 clears the WebView2 environment overrides.
		"WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=--disable-background-networking --disable-component-update --disable-sync --disable-extensions --disable-breakpad --disable-domain-reliability --no-first-run --proxy-server=127.0.0.1:0 --proxy-bypass-list=127.0.0.1 --host-resolver-rules=\"MAP * ~NOTFOUND, EXCLUDE 127.0.0.1\"",
		"WEBVIEW2_USER_DATA_FOLDER=" + filepath.Join(root, "profile"), "windir=" + system,
	}
}

func environment() []uint16 {
	var block []uint16
	for _, v := range privateVars() {
		s, err := windows.UTF16FromString(v)
		check(err == nil)
		block = append(block, s...)
	}
	return append(block, 0)
}

func isolated(exe string, rounds int) {
	runtime.LockOSThread() // keep USER32 calls on the private desktop until process exit
	account, err := windows.GetCurrentProcessToken().GetTokenUser()
	check(err == nil)
	key := account.User.Sid.String() + "\x00" + strings.ToUpper(filepath.Join(root, "state"))
	wailsClass = fmt.Sprintf("QuailHarness.%x", sha256.Sum256([]byte(key)))
	name := wide("qh-" + rand.Text())
	// DESKTOP_CREATEWINDOW | READOBJECTS | ENUMERATE | WRITEOBJECTS. No switch access.
	desktop, _, _ = user.NewProc("CreateDesktopW").Call(uintptr(unsafe.Pointer(name)), 0, 0, 0, 0xc3, 0)
	check(desktop != 0)
	defer user.NewProc("CloseDesktop").Call(desktop)
	old, _, _ := user.NewProc("GetThreadDesktop").Call(uintptr(windows.GetCurrentThreadId()))
	check(old != 0 && old != desktop)
	set := user.NewProc("SetThreadDesktop")
	ok, _, _ := set.Call(desktop)
	check(ok != 0)
	defer set.Call(old)

	if rounds > 0 {
		measureSeries(exe, name, rounds)
		return
	}
	// Keep only the host state between independent processes. A persisted
	// WebView preference must not make a missing host setting look correct.
	for pass, want := range []string{"enabled\n", "off\n", "off\n"} {
		if pass > 0 {
			stage = "清除上一进程的独立 WebView2 配置"
			profile := filepath.Join(root, "profile")
			for i := 0; i < 60 && os.RemoveAll(profile) != nil; i++ {
				time.Sleep(100 * time.Millisecond)
			}
			_, err := os.Lstat(profile)
			check(os.IsNotExist(err))
		}
		launchIsolated(exe, name, nil, func() {
			if pass == 0 {
				// Click again as soon as the first process has claimed its
				// instance, without waiting for WebView2 or the composer.
				waitFor("主进程已登记桌面实例", func() bool {
					ready, err := windows.OpenEvent(windows.SYNCHRONIZE, false, wide(`Local\`+wailsClass))
					if err != nil {
						return false
					}
					windows.CloseHandle(ready)
					return true
				})
				relaunch(exe, name)
				fmt.Println("通过 启动期间再次点击，第二进程正常退出")
			}
			exercise(pass, func() { relaunch(exe, name) })
		})
		stage = "进程和 Job 退出后核对 SSH 偏好"
		check(preferenceIs(root, want))
	}
}

func desktopCommand(exe, dir string) string {
	return windows.ComposeCommandLine([]string{exe, "-demo", "-data", filepath.Join(dir, "state"), "-webview-data", filepath.Join(dir, "profile")})
}

// The second process must exit on its own without opening an error dialog.
// Use the same isolated desktop, Job, state, profile and environment.
func relaunch(exe string, name *uint16) {
	stage = "重复启动同一桌面端，第二进程正常退出"
	var second windows.ProcessInformation
	runInJob(exe, name, nil, &second, func() {
		check(second.ProcessId != proc.ProcessId)
		status, err := windows.WaitForSingleObject(second.Process, 10000)
		check(err == nil && status == windows.WAIT_OBJECT_0)
		var code uint32
		check(windows.GetExitCodeProcess(second.Process, &code) == nil && code == 0)
	})
}

func launchIsolated(exe string, name *uint16, sample *startupSample, exercise func()) {
	var err error
	job, err = windows.CreateJobObject(nil, nil)
	check(err == nil)
	defer windows.CloseHandle(job)
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	check(err == nil)
	defer func() {
		windows.TerminateJobObject(job, 1)
		for i := 0; i < 100 && len(members()) != 0; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		check(len(members()) == 0)
	}()
	stage = "挂起启动并绑定进程树"
	runInJob(exe, name, sample, &proc, exercise)
}

func runInJob(exe string, name *uint16, sample *startupSample, child *windows.ProcessInformation, exercise func()) {
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = name
	cmd := desktopCommand(exe, root)
	env := environment()
	const flags = windows.CREATE_SUSPENDED | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NO_WINDOW
	if sample == nil {
		err := windows.CreateProcess(wide(exe), wide(cmd), nil, nil, false, flags, &env[0], wide(root), &si, child)
		check(err == nil)
	} else {
		closeTrace := sample.create(exe, cmd, si, env, flags, child)
		defer closeTrace()
	}
	defer windows.CloseHandle(child.Process)
	defer windows.CloseHandle(child.Thread)
	if windows.AssignProcessToJobObject(job, child.Process) != nil {
		windows.TerminateProcess(child.Process, 1)
		windows.WaitForSingleObject(child.Process, 3000)
		panic(stage)
	}
	n, err := windows.ResumeThread(child.Thread)
	check(err == nil && n == 1)
	exercise()
}

func members() []uintptr {
	var list struct {
		Assigned, Count uint32
		PIDs            [512]uintptr
	}
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil)
	check(err == nil)
	return list.PIDs[:list.Count]
}

func inJob(pid uint32) bool {
	return pid != 0 && slices.Contains(members(), uintptr(pid))
}

// Find the single workbench listener without connecting or reading its URL.
func workbenchPort(pid uint32) int {
	if !inJob(pid) {
		return 0
	}
	port := 0
	for _, row := range listeners() {
		if row.pid == pid {
			check(row.loopback && port == 0)
			port = row.port
		}
	}
	return port
}

func owner(port int) uint32 {
	pid := listenerPID(port)
	if inJob(pid) {
		return pid
	}
	return 0
}

func listenerPID(port int) uint32 {
	var pid uint32
	for _, row := range listeners() {
		if row.port == port {
			check(row.loopback && pid == 0)
			pid = row.pid
		}
	}
	return pid
}

type listener struct {
	pid      uint32
	port     int
	loopback bool
}

func listeners() []listener {
	var size uint32
	for i := 0; i < 5; i++ {
		buf := make([]uint32, size/4+1)
		status, _, _ := tcpTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, windows.AF_INET, 3, 0) // TCP_TABLE_OWNER_PID_LISTENER
		if status == uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			continue
		}
		check(status == 0)
		rows := make([]listener, buf[0])
		for j := range rows {
			row := buf[1+6*j:]
			rows[j] = listener{row[5], int(bits.ReverseBytes16(uint16(row[2]))), row[1] == 0x0100007f}
		}
		return rows
	}
	panic(stage)
}

var visible []uintptr
var collect = windows.NewCallback(func(hwnd, _ uintptr) uintptr {
	var pid uint32
	windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
	if pid == proc.ProcessId && windows.IsWindowVisible(windows.HWND(hwnd)) {
		visible = append(visible, hwnd)
	}
	return 1
})

func windowsNow() []uintptr {
	visible = nil
	ok, _, _ := user.NewProc("EnumDesktopWindows").Call(desktop, collect, 0)
	check(ok != 0)
	return visible
}

func matches(hwnd uintptr, class, title string) bool {
	var buf [128]uint16
	windows.GetClassName(windows.HWND(hwnd), &buf[0], int32(len(buf)))
	if windows.UTF16ToString(buf[:]) != class {
		return false
	}
	n, _, _ := user.NewProc("GetWindowTextW").Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return n > 0 && strings.TrimSpace(windows.UTF16ToString(buf[:])) == title
}

func verifyWindow(hwnd uintptr) {
	check(inJob(proc.ProcessId) && slices.Contains(windowsNow(), hwnd))
}

func post(hwnd, message uintptr) {
	var pid uint32
	windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
	check(pid == proc.ProcessId)
	parent, _, _ := user.NewProc("GetAncestor").Call(hwnd, 2) // GA_ROOT
	verifyWindow(parent)
	ok, _, _ := user.NewProc("PostMessageW").Call(hwnd, message, 0, 0)
	check(ok != 0)
}
