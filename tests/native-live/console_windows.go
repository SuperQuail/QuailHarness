package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Set only for the opt-in Git regression. The application still gets a
// private profile and a whitelisted PATH, never the caller's entire PATH.
var gitBin string

const gitProjectName = "ConsoleProbe"

func fixtureIdentity(dir string) string {
	f, err := os.Open(dir)
	check(err == nil)
	defer f.Close()
	var i windows.ByHandleFileInformation
	check(windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &i) == nil)
	return fmt.Sprintf("%x-%x-%x-%x", i.VolumeSerialNumber, i.FileIndexHigh, i.FileIndexLow, i.CreationTime.Nanoseconds())
}

func prepareGitFixture() {
	stage = "准备临时 Git 项目"
	git, err := exec.LookPath("git.exe")
	check(err == nil && filepath.IsAbs(git))
	gitBin = filepath.Dir(git)
	state, repo := filepath.Join(root, "state"), filepath.Join(root, gitProjectName)
	check(os.Mkdir(state, 0700) == nil && os.Mkdir(repo, 0700) == nil)
	initRepo := exec.Command(git, "init", "--quiet", "--template=")
	initRepo.Dir = repo
	initRepo.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + gitBin + ";" + filepath.Join(os.Getenv("SystemRoot"), "System32"), "HOME=" + root, "TEMP=" + root, "TMP=" + root, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL="}
	initRepo.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
	check(initRepo.Run() == nil)
	common := filepath.Join(repo, ".git")
	doc, err := json.Marshal(map[string]any{
		"Format":       1,
		"Nodes":        []map[string]any{{"ID": "local"}},
		"Projects":     []map[string]any{{"ID": "p1", "Name": gitProjectName, "DefaultWorkspaceID": "w1", "Version": 1}},
		"Repositories": []map[string]any{{"ID": "r1", "NodeID": "local", "ProjectID": "p1", "Root": common, "Identity": fixtureIdentity(common)}},
		"Workspaces":   []map[string]any{{"ID": "w1", "NodeID": "local", "ProjectID": "p1", "RepositoryID": "r1", "Name": gitProjectName, "Root": repo, "Identity": fixtureIdentity(repo), "Version": 1}},
	})
	check(err == nil)
	check(os.WriteFile(filepath.Join(state, "workbench.lock"), nil, 0600) == nil)
	check(os.WriteFile(filepath.Join(state, "workbench.json"), doc, 0600) == nil)
}

// The console host can be a different process from both Git and the UI.
// Count all visible console windows on this private desktop only.
var consoles = map[uintptr]bool{}
var countConsole = windows.NewCallback(func(hwnd, _ uintptr) uintptr {
	var name [96]uint16
	if windows.IsWindowVisible(windows.HWND(hwnd)) {
		windows.GetClassName(windows.HWND(hwnd), &name[0], int32(len(name)))
		class := windows.UTF16ToString(name[:])
		if class == "ConsoleWindowClass" || class == "CASCADIA_HOSTING_WINDOW_CLASS" {
			consoles[hwnd] = true
		}
	}
	return 1
})

func jobStarts() uint32 {
	var info struct {
		Time                                  [4]int64
		PageFaults, Total, Active, Terminated uint32
	}
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	check(err == nil)
	return info.Total
}

// Observe the private desktop continuously, including while UIA Invoke blocks.
func monitorConsoles() func() {
	ready, stop, done := make(chan bool), make(chan struct{}), make(chan bool, 1)
	go func() {
		runtime.LockOSThread()
		set := user.NewProc("SetThreadDesktop")
		old, _, _ := user.NewProc("GetThreadDesktop").Call(uintptr(windows.GetCurrentThreadId()))
		ok, _, _ := set.Call(desktop)
		if old == 0 || ok == 0 {
			ready <- false
			return
		}
		enumerate := user.NewProc("EnumDesktopWindows")
		ok, _, _ = enumerate.Call(desktop, countConsole, 0)
		ready <- true
		for ok != 0 {
			select {
			case <-stop:
				ok, _, _ = set.Call(old)
				done <- ok != 0
				return
			default:
				time.Sleep(3 * time.Millisecond)
				ok, _, _ = enumerate.Call(desktop, countConsole, 0)
			}
		}
		set.Call(old)
		done <- false
	}()
	check(<-ready)
	return sync.OnceFunc(func() { close(stop); check(<-done) })
}

// WebView2 may expose the formatted JSON in <pre> as multiple text nodes.
func (a *automation) showsUntracked(dialog *automation, probe string) bool {
	const controlTypeProperty, textControl = 30003, 50020
	v := variant{kind: 3, value: textControl} // VT_I4
	var condition, elements *automation
	checkUIA("CreatePropertyCondition", a.result(23, controlTypeProperty, uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&condition))))
	defer condition.release()
	checkUIA("FindAll", dialog.result(6, 4, uintptr(unsafe.Pointer(condition)), uintptr(unsafe.Pointer(&elements))))
	defer elements.release()
	n := elements.number(3)
	check(n >= 0)
	var output strings.Builder
	for i := int32(0); i < n; i++ {
		var text *automation
		check(elements.call(4, uintptr(i), uintptr(unsafe.Pointer(&text))))
		check(inJob(uint32(text.number(processID))))
		if text.onScreen() {
			output.WriteString(text.text(currentName))
		}
		text.release()
	}
	_, data, ok := strings.Cut(output.String(), "{")
	var status struct {
		Untracked []string `json:"untracked"`
	}
	return ok && json.NewDecoder(strings.NewReader("{"+data)).Decode(&status) == nil && slices.Contains(status.Untracked, probe)
}

func checkSessionConsoles(a *automation, hwnd uintptr) {
	stage = "启动本机 Git 会话"
	var launch *automation
	until("Git 项目行的新建会话按钮", func() bool {
		window := a.window(hwnd)
		defer window.release()
		launch = a.visibleNamed(window, "button", "新建会话 "+gitProjectName)
		return launch != nil
	})
	defer launch.release()
	stop := monitorConsoles()
	defer stop()
	launch.invoke(hwnd)
	attempts := 0
	until("进入已有 Git 项目的新会话", func() bool {
		rights := a.control(hwnd, "rights")
		defer rights.release()
		title := a.control(hwnd, "title")
		defer title.release()
		created := title.text(currentName) == "新会话"
		info, err := os.Stat(filepath.Join(root, "state", "workspaces", "w1", "engine"))
		if attempts == 8 {
			fmt.Printf("项目引擎=%t 会话标题=%t 权限菜单=%t 运行进程数=%d\n", err == nil, created, rights != nil, jobStarts())
		}
		attempts++
		return created && rights != nil && rights.onScreen() && err == nil && info.IsDir()
	})
	// A quiet session no longer polls Git. Request a real status refresh and
	// require a new, unique untracked file to appear as well as Job activity.
	window := a.window(hwnd)
	defer window.release()
	var pages, open, dialog, status *automation
	until("更多页面按钮", func() bool {
		pages = a.visibleNamed(window, "button", "更多页面")
		return pages != nil
	})
	defer pages.release()
	popup := pages.actionPattern(hwnd, expandCollapsePattern)
	defer popup.release()
	check(popup.expandState() == collapsed)
	popup.expand()
	until("更多页面菜单中的打开工作区选项", func() bool {
		menu := a.visibleNamed(window, "menu", "更多页面")
		defer menu.release()
		if menu == nil {
			return false
		}
		open = a.visibleNamed(menu, "menuitem", "打开工作区")
		return open != nil
	})
	defer open.release()
	open.invoke(hwnd)
	until("Git 工作区对话框", func() bool {
		dialog = a.visibleNamed(window, "dialog", gitProjectName)
		return dialog != nil
	})
	defer dialog.release()
	until("工作区内的 Git 状态按钮", func() bool {
		status = a.visibleNamed(dialog, "button", "Git 状态")
		return status != nil
	})
	defer status.release()
	const probe = "native-check.txt"
	check(os.WriteFile(filepath.Join(root, gitProjectName, probe), []byte("probe"), 0600) == nil)
	stage = "新建会话后不应弹出命令行"
	before := jobStarts()
	status.invoke(hwnd)
	time.Sleep(12 * time.Second)
	stop()
	started := jobStarts() - before
	fmt.Printf("Git 会话观察 12 秒，后台进程启动 %d 次，可见控制台窗口 %d 个\n", started, len(consoles))
	check(started >= 2 && len(consoles) == 0)
	until("Git 状态中包含未跟踪探针文件", func() bool {
		return a.showsUntracked(dialog, probe)
	})
	stage = "关闭工作区对话框"
	closeButton := a.visibleNamed(dialog, "button", "关闭")
	defer closeButton.release()
	check(closeButton != nil)
	closeButton.invoke(hwnd)
	until("主窗设置按钮恢复可用", func() bool {
		settings := a.control(hwnd, "settingsButton")
		defer settings.release()
		return settings.visible(buttonControl)
	})
}
