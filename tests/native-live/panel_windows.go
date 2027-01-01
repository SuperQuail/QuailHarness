package main

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

func narrowClient(width, dpi int32) bool {
	return dpi > 0 && int64(width)*96 >= 960*int64(dpi) && int64(width)*96 < 1180*int64(dpi)
}

func windowSize(hwnd uintptr, method string) (int32, int32) {
	verifyWindow(hwnd)
	var r windows.Rect
	ok, _, _ := user.NewProc(method).Call(hwnd, uintptr(unsafe.Pointer(&r)))
	check(ok != 0 && r.Right > r.Left && r.Bottom > r.Top)
	return r.Right - r.Left, r.Bottom - r.Top
}

func (a *automation) checkNarrowPanel(hwnd uintptr) {
	stage = "核对隔离主窗与 DPI"
	verifyWindow(hwnd)
	// Per-monitor v2 prevents USER32 from virtualizing coordinates for the
	// helper. Do not change process-wide DPI or any monitor settings.
	setDPI := user.NewProc("SetThreadDpiAwarenessContext")
	old, _, _ := setDPI.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	check(old != 0)
	defer setDPI.Call(old)
	dpi, _, _ := user.NewProc("GetDpiForWindow").Call(hwnd)
	check(dpi >= 96 && dpi <= 960)
	width, height := windowSize(hwnd, "GetWindowRect")
	resize := func(w int32) {
		verifyWindow(hwnd)
		check(matches(hwnd, wailsClass, "QuailHarness"))
		const flags = 0x2 | 0x4 | 0x10 | 0x200 // no move, Z order, activation or owner rearrangement
		ok, _, _ := user.NewProc("SetWindowPos").Call(hwnd, 0, 0, 0, uintptr(w), uintptr(height), flags)
		check(ok != 0)
	}
	resize(int32(1040 * dpi / 96))
	until("主窗客户区进入 960 至 1180 逻辑像素之间", func() bool {
		w, _ := windowSize(hwnd, "GetClientRect")
		if !narrowClient(w, int32(dpi)) {
			return false
		}
		fmt.Printf("主窗客户区宽 %d px，DPI %d，逻辑宽度 %.1f\n", w, dpi, float64(w)*96/float64(dpi))
		return true
	})
	for i, step := range []struct {
		name, label string
		state       int32
	}{
		{"窄屏任务面板默认收起", "打开任务面板", collapsed},
		{"展开任务面板并看到两个图标页签", "关闭任务面板", expanded},
		{"再次收起任务面板并移除内容", "打开任务面板", collapsed},
	} {
		var button *automation
		until(step.name, func() bool {
			w, _ := windowSize(hwnd, "GetClientRect")
			check(narrowClient(w, int32(dpi)))
			panel := a.control(hwnd, "detail")
			defer panel.release()
			if step.state == expanded {
				if panel == nil || !panel.onScreen() {
					return false
				}
				for _, name := range []string{"TODO", "AGENTS"} {
					tab := a.visibleNamed(panel, "tab", name)
					if tab == nil {
						return false
					}
					tab.release()
				}
			} else if panel != nil {
				return false
			}
			button = a.control(hwnd, "inspect")
			if button.visible(buttonControl) && button.text(currentName) == step.label {
				return true
			}
			button.release()
			return false
		})
		defer button.release()
		// WebView2 maps aria-expanded to ExpandCollapse instead of Invoke.
		stage = "核对任务按钮的展开状态"
		pattern := button.actionPattern(hwnd, expandCollapsePattern)
		defer pattern.release()
		check(pattern.expandState() == step.state)
		switch i {
		case 0:
			stage = "展开任务面板"
			pattern.expand()
		case 1:
			stage = "收起任务面板"
			checkUIA("Collapse", pattern.result(4))
		}
	}
	resize(width)
	until("隔离主窗还原原有尺寸", func() bool {
		w, h := windowSize(hwnd, "GetWindowRect")
		return width == w && height == h
	})
}
