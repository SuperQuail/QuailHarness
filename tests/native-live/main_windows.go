package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

var stage = "检查集成产物"

func check(ok bool) {
	if !ok {
		panic(stage)
	}
}

func executable(cwd string, args []string) (string, bool) {
	const name = "QuailHarness.exe"
	flags := flag.NewFlagSet("native-live", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	exe := flags.String("exe", filepath.Join(cwd, "..", "..", "build", "bin", name), "absolute path")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !filepath.IsAbs(*exe) ||
		len(filepath.VolumeName(*exe)) != 2 || !strings.EqualFold(filepath.Base(*exe), name) {
		return "", false
	}
	info, err := os.Lstat(*exe)
	return *exe, err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func main() {
	defer func() {
		failed := recover() != nil
		if root != "" {
			for i := 0; i < 60 && os.RemoveAll(root) != nil; i++ {
				time.Sleep(100 * time.Millisecond)
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				fmt.Println("临时目录清理失败")
				failed = true
			}
		}
		if failed {
			fmt.Println("失败", stage)
			os.Exit(1)
		}
		fmt.Println("通过，隔离进程和临时目录已清理")
	}()
	cwd, err := os.Getwd()
	check(err == nil && filepath.Base(cwd) == "native-live" && filepath.Base(filepath.Dir(cwd)) == "tests")
	exe, ok := executable(cwd, os.Args[1:])
	check(ok)
	root = privateRoot(cwd)
	var rounds int
	if n := os.Getenv("QH_NATIVE_STARTUP"); n != "" {
		stage = "检查启动测试次数和专用构建路径"
		rounds, err = strconv.Atoi(n)
		check(err == nil && rounds >= 1 && rounds <= 20 && len(os.Args) > 1 && os.Getenv("QH_NATIVE_GIT") == "")
		prepareGitFixture()
		seedHistories()
	} else if os.Getenv("QH_NATIVE_GIT") == "1" {
		prepareGitFixture()
	}
	stage = "创建独立桌面和 Job"
	isolated(exe, rounds)
}

func until(label string, test func() bool) {
	stage = label
	for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(150 * time.Millisecond) {
		if test() {
			fmt.Println("通过", label)
			return
		}
	}
	diagnose()
	panic(stage)
}

func diagnose() {
	var code uint32
	check(windows.GetExitCodeProcess(proc.Process, &code) == nil)
	fmt.Printf("进程状态=%#x Job成员=%d 窗口=%d\n", code, len(members()), len(windowsNow()))
	for _, sub := range []string{"state", "profile", "profile/EBWebView"} {
		items, _ := os.ReadDir(filepath.Join(root, sub))
		fmt.Println(sub, len(items))
	}
}

func webviewReady() bool {
	info, err := os.Stat(filepath.Join(root, "profile", "EBWebView"))
	if err != nil || !info.IsDir() {
		return false
	}
	for _, member := range members() {
		if uint32(member) == proc.ProcessId {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(member))
		if err != nil {
			continue
		}
		var buf [32768]uint16
		n := uint32(len(buf))
		err = windows.QueryFullProcessImageName(h, 0, &buf[0], &n)
		windows.CloseHandle(h)
		if err == nil && strings.EqualFold(filepath.Base(windows.UTF16ToString(buf[:n])), "msedgewebview2.exe") {
			return true
		}
	}
	return false
}

var wailsClass string

const (
	draft = "qh-native-draft"
	// --q-fg in packages/ui/src/styles.css, in Windows COLORREF (BGR) order.
	light = 0x191919
	dark  = 0xf3f1f0
)

func (a *automation) openSettings(hwnd uintptr) {
	button := a.control(hwnd, "settingsButton")
	defer button.release()
	check(button.visible(buttonControl))
	button.invoke(hwnd)
}

func (e *automation) showsAppearance(mode string) bool {
	return e.visible(buttonControl) && e.text(currentName) == "外观："+mode
}

func (a *automation) appearanceMenu(hwnd uintptr) *automation {
	// Popover portals the menu into the theme container, outside the trigger.
	window := a.window(hwnd)
	defer window.release()
	return a.visibleNamed(window, "menu", "外观")
}

func (a *automation) selectDark(hwnd uintptr, appearance *automation, both func() bool) {
	// WebView2 exposes ExpandCollapse on the popup button and Invoke on the item.
	stage = "检查外观按钮的 ExpandCollapse 接口和初始收起状态"
	check(both() && appearance.showsAppearance("浅色"))
	popup := appearance.actionPattern(hwnd, expandCollapsePattern)
	defer popup.release()
	check(popup.expandState() == collapsed)
	stage = "通过 UIA Expand 展开设置窗外观菜单"
	popup.expand()
	until("外观按钮报告展开状态", func() bool {
		check(both())
		return popup.expandState() == expanded
	})
	var menu *automation
	until("设置窗显示可见的外观菜单", func() bool {
		check(both() && popup.expandState() == expanded)
		menu = a.appearanceMenu(hwnd)
		return menu != nil
	})
	defer menu.release()
	stage = "读取外观菜单的 AutomationId"
	menuID := menu.text(currentAutomationID)
	check(menuID != "")
	var item *automation
	until("外观菜单内有可见的深色单选项", func() bool {
		check(both() && popup.expandState() == expanded && menu.onScreen())
		item = a.visibleNamed(menu, "menuitemradio", "深色")
		return item != nil
	})
	defer item.release()
	stage = "通过 UIA Invoke 点击深色选项"
	item.invoke(hwnd)
	until("原外观按钮收起", func() bool {
		check(both())
		return popup.expandState() == collapsed
	})
	// A hidden or disabled portal is not proof of removal. FindFirst must
	// succeed and return no element for the original generated ID.
	until("设置窗选中深色且原外观菜单已移除", func() bool {
		check(both() && popup.expandState() == collapsed)
		if !appearance.showsAppearance("深色") {
			return false
		}
		remaining := a.control(hwnd, menuID)
		defer remaining.release()
		return remaining == nil
	})
}

func exercise(pass int, relaunch func()) {
	var mainHWND, panelHWND uintptr
	var hostPort int
	until("隔离工作台回环端口归属和 WebView2 进程", func() bool {
		status, err := windows.WaitForSingleObject(proc.Process, 0)
		check(err == nil && status == uint32(windows.WAIT_TIMEOUT))
		hostPort = workbenchPort(proc.ProcessId)
		return hostPort > 0 && owner(hostPort) == proc.ProcessId && webviewReady()
	})
	until("唯一可见 Wails 主窗", func() bool {
		w := windowsNow()
		if len(w) != 1 || !matches(w[0], wailsClass, "QuailHarness") {
			return false
		}
		mainHWND = w[0]
		return true
	})
	stage = "隔离桌面 UIA 初始化"
	check(windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED) == nil)
	defer windows.CoUninitialize()
	a := newAutomation()
	defer a.release()
	until("React 输入区和设置按钮", func() bool {
		entry := a.control(mainHWND, "entry")
		defer entry.release()
		button := a.control(mainHWND, "settingsButton")
		defer button.release()
		return entry.visible(editControl) && button.visible(buttonControl)
	})
	if pass != 0 {
		a.checkRestart(mainHWND, pass, hostPort)
		return
	}
	stage = "输入未发送草稿"
	entry := a.control(mainHWND, "entry")
	defer entry.release()
	entry.setValue(draft)
	preserved := func(color int32) bool {
		e := a.control(mainHWND, "entry")
		defer e.release()
		return e.visible(editControl) && e.value() == draft && e.foreground() == color
	}
	until("主窗浅色外观和草稿", func() bool { return preserved(light) })
	a.checkCaption(mainHWND, "主窗")
	until("主窗还原后草稿保留", func() bool { return preserved(light) })
	stage = "点击设置"
	a.openSettings(mainHWND)
	until("独立 Wails 设置窗和外观控件", func() bool {
		w := windowsNow()
		if len(w) != 2 || !slices.Contains(w, mainHWND) {
			return false
		}
		for _, h := range w {
			if h != mainHWND {
				panelHWND = h
			}
		}
		if !matches(panelHWND, wailsClass, "QuailHarness 设置") {
			return false
		}
		appearance := a.control(panelHWND, "appearance")
		defer appearance.release()
		other := a.control(panelHWND, "entry")
		defer other.release()
		return other == nil && appearance.showsAppearance("浅色")
	})
	both := func() bool {
		w := windowsNow()
		return len(w) == 2 && slices.Contains(w, mainHWND) && slices.Contains(w, panelHWND)
	}
	// Compare the two windows on the private desktop only.
	inFront := func(first, second uintptr) bool {
		w := windowsNow()
		return len(w) == 2 && w[0] == first && w[1] == second
	}
	isMinimised := func() bool {
		iconic, _, _ := user.NewProc("IsIconic").Call(mainHWND)
		return iconic != 0
	}
	minimiseMain := func() {
		stage = "设置窗打开时最小化主窗"
		window := a.window(mainHWND)
		defer window.release()
		button := a.visibleNamed(window, "button", "最小化窗口")
		defer button.release()
		check(button.visible(buttonControl))
		button.invoke(mainHWND)
		until("主窗已最小化，设置窗仍在", func() bool { return both() && isMinimised() })
	}
	a.checkCaption(panelHWND, "设置窗")
	check(both() && preserved(light))
	stage = "重复点击仍只有原来的两个窗口"
	appearance := a.control(panelHWND, "appearance")
	defer appearance.release()
	a.openSettings(mainHWND)
	for i := 0; i < 8; i++ {
		time.Sleep(200 * time.Millisecond)
		check(both())
	}
	// Retain both UIA references across the second click to catch page reloads.
	check(entry.value() == draft && appearance.showsAppearance("浅色"))
	fmt.Println("通过", stage)
	checkRelaunch := func(label string, maximised bool) {
		relaunch()
		until(label, func() bool {
			zoomed, _, _ := user.NewProc("IsZoomed").Call(mainHWND)
			return inFront(mainHWND, panelHWND) && !isMinimised() && (zoomed != 0) == maximised &&
				owner(hostPort) == proc.ProcessId && entry.value() == draft && appearance.showsAppearance("浅色")
		})
	}
	until("再次启动前设置窗位于主窗前", func() bool { return inFront(panelHWND, mainHWND) })
	checkRelaunch("重复启动将原主窗带到设置窗前，保留双窗、端口和草稿", false)
	minimiseMain()
	checkRelaunch("重复启动还原原主窗，保留双窗、端口和草稿", false)
	maximise := a.captionButton(mainHWND, false)
	defer maximise.release()
	maximise.invoke(mainHWND)
	var restore *automation
	until("再次启动前确认主窗已最大化", func() bool {
		restore = a.captionButton(mainHWND, true)
		return restore != nil
	})
	defer restore.release()
	a.openSettings(mainHWND)
	until("设置窗仍能遮挡最大化的主窗", func() bool { return inFront(panelHWND, mainHWND) })
	checkRelaunch("重复启动唤起主窗并保持最大化", true)
	restore.invoke(mainHWND)
	a.openSettings(mainHWND)
	until("唤起主窗后仍可复用设置窗", func() bool { return inFront(panelHWND, mainHWND) })
	a.selectDark(panelHWND, appearance, both)
	until("主窗应用深色外观并保留草稿", func() bool {
		check(both())
		return preserved(dark)
	})
	closePanel := func() {
		stage = "原生关闭设置"
		post(panelHWND, 0x10)
		until("关闭设置后主窗和草稿保留", func() bool {
			w := windowsNow()
			return len(w) == 1 && w[0] == mainHWND && preserved(dark)
		})
	}
	closePanel()
	// A modal WebView dialog can detach the inert composer's UIA node.
	// Keep it outside the double-open test's retained-reference interval.
	a.checkFirstUse(mainHWND)
	a.checkNarrowPanel(mainHWND)
	until("SSH 确认和窄屏任务栏操作后保留深色外观与原草稿", func() bool { return preserved(dark) })
	stage = "再次打开设置"
	a.openSettings(mainHWND)
	until("原设置 HWND 复用且深色外观保留", func() bool {
		if !both() || !matches(panelHWND, wailsClass, "QuailHarness 设置") {
			return false
		}
		field := a.control(panelHWND, "appearance")
		defer field.release()
		return field.showsAppearance("深色") && preserved(dark)
	})
	if gitBin != "" {
		closePanel()
		checkSessionConsoles(a, mainHWND)
		a.openSettings(mainHWND)
		until("退出前重新打开设置", both)
	}
	chooseExit := func(id, title string) {
		var button *automation
		until("主窗内退出确认框显示“"+title+"”", func() bool {
			check(both()) // No system TaskDialog or MessageBox.
			button = a.control(mainHWND, id)
			if button.visible(buttonControl) && button.text(currentName) == title {
				return true
			}
			button.release()
			return false
		})
		defer button.release()
		button.invoke(mainHWND)
	}
	cancelExit := func() {
		chooseExit("cancelExit", "取消")
		until("取消后退出确认框消失且双窗保留", func() bool {
			check(both() && owner(hostPort) == proc.ProcessId)
			button := a.control(mainHWND, "confirmExit")
			defer button.release()
			return button == nil && (gitBin != "" || preserved(dark))
		})
	}
	until("设置窗遮挡未最小化的主窗", func() bool {
		return inFront(panelHWND, mainHWND) && !isMinimised()
	})
	post(mainHWND, 0x10)
	until("外部关闭使主窗回到设置窗前", func() bool {
		return inFront(mainHWND, panelHWND) && !isMinimised()
	})
	cancelExit()
	minimiseMain()
	stage = "从外部连续两次请求关闭最小化的主窗"
	check(owner(hostPort) == proc.ProcessId)
	post(mainHWND, 0x10)
	post(mainHWND, 0x10)
	until("退出确认时主窗已还原并位于设置窗前", func() bool {
		return inFront(mainHWND, panelHWND) && !isMinimised()
	})
	cancelExit()
	stage = "点击主窗标题栏关闭按钮"
	window := a.window(mainHWND)
	defer window.release()
	closeButton := a.visibleNamed(window, "button", "关闭窗口")
	defer closeButton.release()
	check(closeButton.visible(buttonControl))
	closeButton.invoke(mainHWND)
	chooseExit("confirmExit", "退出")
	checkShutdown(hostPort)
}

func checkShutdown(hostPort int) {
	until("主进程以零退出、工作台端口停止监听且窗口关闭", func() bool {
		status, err := windows.WaitForSingleObject(proc.Process, 0)
		check(err == nil)
		if status == windows.WAIT_OBJECT_0 {
			var code uint32
			check(windows.GetExitCodeProcess(proc.Process, &code) == nil && code == 0)
			return listenerPID(hostPort) == 0 && len(windowsNow()) == 0
		}
		return false
	})
}
