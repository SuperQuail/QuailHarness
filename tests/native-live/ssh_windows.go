package main

import (
	"os"
	"path/filepath"
)

const (
	firstSSH   = "连接 SSH 主机 首次使用需确认"
	allowedSSH = "连接 SSH 主机 直接登录或使用 OpenSSH 别名"
	disableSSH = "禁用 SSH"
)

// Use the global project menu, not a project's add-target menu. The real
// menuitem name includes the description of the current host preference.
func (a *automation) projectAction(hwnd uintptr, itemName string) {
	window := a.window(hwnd)
	defer window.release()
	var trigger *automation
	until("项目栏的打开项目菜单按钮可用", func() bool {
		trigger = a.visibleNamed(window, "button", "打开项目")
		return trigger != nil
	})
	defer trigger.release()
	popup := trigger.actionPattern(hwnd, expandCollapsePattern)
	defer popup.release()
	check(popup.expandState() == collapsed)
	popup.expand()
	var item *automation
	until("项目菜单显示“"+itemName+"”", func() bool {
		menu := a.visibleNamed(window, "menu", "打开项目")
		defer menu.release()
		if menu == nil || popup.expandState() != expanded {
			return false
		}
		if itemName == firstSSH {
			disable := a.named(menu, "menuitem", disableSSH, false)
			defer disable.release()
			check(disable == nil)
		}
		item = a.visibleNamed(menu, "menuitem", itemName)
		return item != nil
	})
	defer item.release()
	item.invoke(hwnd)
}

func (a *automation) consent(hwnd uintptr, before string, accept bool) {
	title, confirm := "启用 SSH", "确认启用"
	disable := before == "enabled\n"
	if disable {
		title, confirm = disableSSH, "确认禁用"
	}
	window := a.window(hwnd)
	defer window.release()
	var action *automation
	until(title+"需显式确认，未打开连接表单或提前改变偏好", func() bool {
		// "禁用 SSH" names both the departing menu item and the incoming
		// dialog. Wait for the distinct confirm button before querying the
		// title, so UIA never inspects the item while it is being detached.
		if disable {
			ready := a.visibleNamed(window, "button", confirm)
			defer ready.release()
			if ready == nil {
				return false
			}
		}
		dialog := a.visibleNamed(window, "dialog", title)
		defer dialog.release()
		if dialog == nil {
			return false
		}
		host := a.control(hwnd, "sshAddress")
		defer host.release()
		check(host == nil && preferenceIs(root, before))
		ok := a.visibleNamed(dialog, "button", confirm)
		cancel := a.visibleNamed(dialog, "button", "取消")
		if ok == nil || cancel == nil {
			ok.release()
			cancel.release()
			return false
		}
		if accept {
			action = ok
			cancel.release()
		} else {
			action = cancel
			ok.release()
		}
		return true
	})
	defer action.release()
	action.invoke(hwnd)
	if accept && !disable {
		a.cancelEmptyForm(hwnd)
		return
	}
	if accept {
		before = "off\n"
	}
	a.checkDialogClosed(hwnd, title, before)
}

func (a *automation) checkDialogClosed(hwnd uintptr, title, preference string) {
	// Wait for the live composer before querying the old dialog. Elements
	// being detached can become invalid between UIA FindAll and GetElement.
	until("关闭“"+title+"”后主窗输入区恢复", func() bool {
		entry := a.control(hwnd, "entry")
		defer entry.release()
		return entry.visible(editControl)
	})
	stage = "核对原对话框已移除"
	window := a.window(hwnd)
	defer window.release()
	dialog := a.named(window, "dialog", title, false)
	defer dialog.release()
	check(dialog == nil)
	stage = "核对关闭后的宿主偏好"
	check(preferenceIs(root, preference))
}

// The profile is empty. Inspect the disabled submit button but only ever
// invoke Cancel. No alias, directory, credentials or network target is supplied.
func (a *automation) cancelEmptyForm(hwnd uintptr) {
	const title = "连接 SSH 主机"
	window := a.window(hwnd)
	defer window.release()
	var cancel *automation
	until("偏好已启用，空主机与空用户名的登录按钮禁用", func() bool {
		dialog := a.visibleNamed(window, "dialog", title)
		defer dialog.release()
		if dialog == nil {
			return false
		}
		host := a.control(hwnd, "sshAddress")
		defer host.release()
		user := a.control(hwnd, "sshUsername")
		defer user.release()
		if host == nil || user == nil {
			return false
		}
		submit := a.named(dialog, "button", "登录", false)
		defer submit.release()
		_, err := os.Lstat(filepath.Join(root, ".ssh"))
		check(os.IsNotExist(err) && preferenceIs(root, "enabled\n"))
		check(host.emptyEdit(hwnd) && user.emptyEdit(hwnd))
		check(submit != nil && submit.number(isEnabled) == 0 && submit.number(isOffscreen) == 0)
		cancel = a.visibleNamed(dialog, "button", "取消")
		return cancel != nil
	})
	defer cancel.release()
	cancel.invoke(hwnd)
	a.checkDialogClosed(hwnd, title, "enabled\n")
}

func (a *automation) checkFirstUse(hwnd uintptr) {
	stage = "普通首次启动，无 SSH 预授权"
	check(preferenceIs(root, ""))
	a.projectAction(hwnd, firstSSH)
	a.consent(hwnd, "", false)
	a.projectAction(hwnd, firstSSH)
	a.consent(hwnd, "", true)
}

func (a *automation) checkRestart(hwnd uintptr, pass, port int) {
	stage = "空白 WebView2 重启，核对保存的深色设置与 SSH 偏好"
	entry := a.control(hwnd, "entry")
	defer entry.release()
	entry.setValue(draft)
	until(stage, func() bool { return entry.value() == draft && entry.foreground() == dark })
	if pass == 1 {
		check(preferenceIs(root, "enabled\n"))
		a.projectAction(hwnd, allowedSSH)
		a.cancelEmptyForm(hwnd)
		a.projectAction(hwnd, disableSSH)
		a.consent(hwnd, "enabled\n", false)
		a.projectAction(hwnd, disableSSH)
		a.consent(hwnd, "enabled\n", true)
	} else {
		check(pass == 2 && preferenceIs(root, "off\n"))
	}
	a.projectAction(hwnd, firstSSH)
	a.consent(hwnd, "off\n", false)
	check(preferenceIs(root, "off\n") && owner(port) == proc.ProcessId)
	post(hwnd, 0x10)
	var exit *automation
	until("重启后原主窗显示退出确认", func() bool {
		check(len(windowsNow()) == 1 && owner(port) == proc.ProcessId)
		exit = a.control(hwnd, "confirmExit")
		if exit.visible(buttonControl) && exit.text(currentName) == "退出" {
			return true
		}
		exit.release()
		return false
	})
	defer exit.release()
	exit.invoke(hwnd)
	checkShutdown(port)
}
