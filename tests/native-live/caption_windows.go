package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Compare the rendered button order with the actual HWND state. IsZoomed
// reads only this verified window and never switches the input desktop.
func (a *automation) captionButton(hwnd uintptr, maximized bool) *automation {
	window := a.window(hwnd)
	defer window.release()
	zoomed, _, _ := user.NewProc("IsZoomed").Call(hwnd)
	if (zoomed != 0) != maximized {
		return nil
	}
	title := "最大化窗口"
	if maximized {
		title = "还原窗口"
	}
	left := a.visibleNamed(window, "button", "最小化窗口")
	defer left.release()
	right := a.visibleNamed(window, "button", "关闭窗口")
	defer right.release()
	middle := a.visibleNamed(window, "button", title)
	var bounds [3]windows.Rect
	for i, button := range []*automation{left, middle, right} {
		if !button.visible(buttonControl) || !button.call(boundingRectangle, uintptr(unsafe.Pointer(&bounds[i]))) {
			middle.release()
			return nil
		}
	}
	// Fractional display scaling may round neighboring edges one pixel apart.
	for i := 1; i < len(bounds); i++ {
		prev, next := bounds[i-1], bounds[i]
		if prev.Right > next.Left+1 || prev.Top >= next.Bottom || prev.Bottom <= next.Top {
			middle.release()
			return nil
		}
	}
	return middle
}

func (a *automation) checkCaption(hwnd uintptr, name string) {
	labels := []string{"最小化、最大化、关闭顺序", "已最大化，中央按钮为还原", "已还原，中央按钮为最大化"}
	for i, label := range labels {
		var button *automation
		until(name+label, func() bool {
			button = a.captionButton(hwnd, i == 1)
			return button != nil
		})
		defer button.release()
		if i < len(labels)-1 {
			stage = name + "执行窗口中央按钮"
			button.invoke(hwnd)
		}
	}
}
