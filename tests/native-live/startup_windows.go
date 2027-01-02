package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func seedHistories() {
	stage = "准备独立数据库与两段普通历史"
	path := os.Getenv("QH_NATIVE_SEED")
	info, err := os.Lstat(path)
	check(err == nil && filepath.IsAbs(path) && len(filepath.VolumeName(path)) == 2 && strings.EqualFold(filepath.Base(path), "seed.exe") && info.Mode().IsRegular())
	cmd := exec.Command(path)
	cmd.Dir, cmd.Env = root, privateVars()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
	check(cmd.Run() == nil)
}

func waitFor(label string, ready func() bool) {
	stage = label
	for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
		if ready() {
			return
		}
		status, err := windows.WaitForSingleObject(proc.Process, 0)
		if err != nil || status != uint32(windows.WAIT_TIMEOUT) {
			var code uint32
			if windows.GetExitCodeProcess(proc.Process, &code) == nil {
				fmt.Printf("测试进程提前退出，退出码=%#x\n", code)
			}
			panic(stage)
		}
	}
	diagnose()
	panic(stage)
}

func since(start time.Time) float64 { return float64(time.Since(start).Microseconds()) / 1000 }

func (s *startupSample) exercise() {
	var created, exit, kernel, userTime windows.Filetime
	check(windows.GetProcessTimes(proc.Process, &created, &exit, &kernel, &userTime) == nil)
	now := time.Now()
	origin := now.Add(time.Unix(0, created.Nanoseconds()).Sub(now))
	var hwnd uintptr
	waitFor("Win32 确认可见主窗", func() bool {
		// Before the first HWND exists EnumDesktopWindows can return zero.
		// Only a positive enumeration with the right PID, class and title counts.
		visible = nil
		ok, _, _ := user.NewProc("EnumDesktopWindows").Call(desktop, collect, 0)
		if ok == 0 {
			return false
		}
		w := visible
		if len(w) != 1 || !matches(w[0], wailsClass, "QuailHarness") {
			return false
		}
		hwnd = w[0]
		return true
	})
	s.ms["visible"] = since(origin)
	lookup := time.Now()
	var entry *automation
	waitFor("原生可见输入区", func() bool {
		entry = s.a.control(hwnd, "entry")
		if entry.visible(editControl) {
			return true
		}
		entry.release()
		return false
	})
	defer entry.release()
	s.ms["uia_find_entry"] = since(lookup)
	stage = "UIA 写入并回读草稿"
	write := time.Now()
	entry.setValue(draft)
	s.ms["uia_set_value"] = since(write)
	read := time.Now()
	waitFor(stage, func() bool { return entry.value() == draft })
	s.ms["uia_read_value"] = since(read)
	s.ms["input"] = since(origin)
	waitFor("真实发送按钮启用", func() bool {
		button := s.a.control(hwnd, "send")
		defer button.release()
		return button.visible(buttonControl) && button.text(currentName) == "发送"
	})
	s.ms["send_enabled"] = since(origin)
	s.ms["uia_find_send"] = s.ms["send_enabled"] - s.ms["input"]
	s.readUntil(milestones[:len(milestones)-1]...)
	s.ms["home"] = max(s.ms["visible"], s.ms["first_paint"], s.ms["interactive"], s.ms["input"], s.ms["send_enabled"])
	stage = "核对进程、回环监听和独立 WebView2"
	port := workbenchPort(proc.ProcessId)
	check(port > 0 && owner(port) == proc.ProcessId && webviewReady() && s.ms["process_start"] == 0)
	if s.count > 1 {
		waitFor("展开首个 Git 项目", func() bool {
			window := s.a.window(hwnd)
			defer window.release()
			project := s.a.visibleNamed(window, "button", gitProjectName)
			defer project.release()
			if project == nil {
				return false
			}
			panel := project.actionPattern(hwnd, expandCollapsePattern)
			defer panel.release()
			check(panel.expandState() == collapsed)
			panel.expand()
			return true
		})
	}
	s.history(hwnd, "history-A", "first")
	s.history(hwnd, "history-B", "second")
	s.history(hwnd, "history-A", "return")
	if os.Getenv("QH_NATIVE_DOM") == "1" {
		waitFor("核对 WebView2 内三次点击至正文呈现耗时", func() bool {
			out := s.a.control(hwnd, "qhHistoryTimes")
			defer out.release()
			if out == nil {
				return false
			}
			var ms []float64
			check(json.Unmarshal([]byte(out.text(currentName)), &ms) == nil && len(ms) == 3)
			for _, v := range ms {
				check(v > 0 && v <= 25000)
			}
			s.ms["dom_first"], s.ms["dom_second"], s.ms["dom_return"] = ms[0], ms[1], ms[2]
			return true
		})
	}
	post(hwnd, 0x10)
	waitFor("正常确认退出", func() bool {
		button := s.a.control(hwnd, "confirmExit")
		defer button.release()
		if !button.visible(buttonControl) || button.text(currentName) != "退出" {
			return false
		}
		button.invoke(hwnd)
		return true
	})
	stage = "主窗退出后进程、窗口与监听全部关闭"
	status, err := windows.WaitForSingleObject(proc.Process, 25000)
	var code uint32
	check(err == nil && status == windows.WAIT_OBJECT_0 && windows.GetExitCodeProcess(proc.Process, &code) == nil && code == 0)
	check(listenerPID(port) == 0 && len(windowsNow()) == 0)
	s.readUntil("shutdown")
}

func (s *startupSample) history(hwnd uintptr, title, step string) {
	var row *automation
	waitFor("历史会话按钮 "+title, func() bool {
		window := s.a.window(hwnd)
		defer window.release()
		row = s.a.visibleNamed(window, "button", title)
		return row != nil
	})
	defer row.release()
	invoke := row.actionPattern(hwnd, invokePattern)
	defer invoke.release()
	condition := s.a.stringCondition(nameProperty, "reply-"+title+"-5")
	defer condition.release()
	window := s.a.window(hwnd)
	defer window.release()
	start := time.Now()
	checkUIA("Invoke", invoke.result(3))
	invoked := since(start)
	waitFor("正文末条回复可见 "+title, func() bool {
		var text *automation
		checkUIA("FindFirst", window.result(5, 4, uintptr(unsafe.Pointer(condition)), uintptr(unsafe.Pointer(&text))))
		defer text.release()
		return text != nil && inJob(uint32(text.number(processID))) && text.onScreen()
	})
	elapsed := since(start)
	s.ms["history_"+step] = elapsed
	s.ms["uia_invoke_"+step] = invoked
	s.ms["uia_wait_"+step] = elapsed - invoked
	heading := s.a.control(hwnd, "title")
	defer heading.release()
	check(heading.text(currentName) == title)
}

func percentile(v []float64, p int) float64 {
	x := slices.Clone(v)
	slices.Sort(x)
	return x[(p*len(x)+99)/100-1]
}

func measureSeries(exe string, name *uint16, rounds int) {
	stage = "隔离桌面 UIA 初始化"
	check(windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED) == nil)
	defer windows.CoUninitialize()
	a := newAutomation()
	defer a.release()
	data := map[int]map[string][]float64{1: {}, 50: {}}
	keys := slices.Concat(milestones, observations)
	if os.Getenv("QH_NATIVE_DOM") == "1" {
		keys = append(keys, "dom_first", "dom_second", "dom_return")
	}
	for i := 0; i < rounds; i++ {
		order := []int{1, 50}
		if i%2 == 1 {
			slices.Reverse(order)
		}
		for _, n := range order {
			stage = "复制已关闭的临时索引与历史"
			source := "single"
			if n == 50 {
				source = "fifty"
			}
			check(os.CopyFS(filepath.Join(root, "state"), os.DirFS(filepath.Join(root, source))) == nil)
			entries, err := os.ReadDir(filepath.Join(root, "state", "workspaces"))
			check(err == nil && len(entries) == n)
			s := startupSample{a: a, count: n, ms: make(map[string]float64)}
			launchIsolated(exe, name, &s, s.exercise)
			fmt.Printf("样本 %d 工作区 %d", i+1, n)
			for _, k := range keys {
				v, ok := s.ms[k]
				check(ok && v >= 0)
				data[n][k] = append(data[n][k], v)
				fmt.Printf(" %s=%.2f", k, v)
			}
			fmt.Println()
			stage = "清理本次 WebView2 和工作台状态"
			for _, sub := range []string{"profile", "state"} {
				path := filepath.Join(root, sub)
				for j := 0; j < 60 && os.RemoveAll(path) != nil; j++ {
					time.Sleep(100 * time.Millisecond)
				}
				_, err := os.Stat(path)
				check(os.IsNotExist(err))
			}
		}
	}
	fmt.Printf("每组 %d 次，单位 ms，按最近秩取 P50 / P95，差值为 50 减 1\n", rounds)
	for _, k := range keys {
		x, y := data[1][k], data[50][k]
		fmt.Printf("%s 1=%.2f/%.2f 50=%.2f/%.2f 差值=%.2f/%.2f\n", k, percentile(x, 50), percentile(x, 95), percentile(y, 50), percentile(y, 95), percentile(y, 50)-percentile(x, 50), percentile(y, 95)-percentile(x, 95))
	}
}
