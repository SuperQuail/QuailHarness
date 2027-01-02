package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDesktopCommand(t *testing.T) {
	const dir, exe = `F:\native smoke`, `F:\QA builds\QuailHarness.exe`
	args, err := windows.DecomposeCommandLine(desktopCommand(exe, dir))
	want := []string{exe, "-demo", "-data", dir + `\state`, "-webview-data", dir + `\profile`}
	if err != nil || !slices.Equal(args, want) {
		t.Fatal("启动参数须为独立演示目录，不能预先授予或禁用 SSH")
	}
}

func TestPrivateDemoPreference(t *testing.T) {
	dir := privateRoot(t.TempDir())
	state := filepath.Join(dir, "state")
	settings := filepath.Join(state, "settings")
	if err := os.MkdirAll(settings, 0700); err != nil {
		t.Fatal(err)
	}
	if !privatePath(dir, true) || !privatePath(state, true) || !privatePath(settings, true) || !preferenceIs(dir, "") {
		t.Fatal("私有根目录、子目录或初始偏好错误")
	}
	file := filepath.Join(settings, "desktop-ssh")
	for _, value := range []string{"enabled\n", "off\n", "", "enabled", "off\nextra"} {
		if err := os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if !privatePath(file, false) || preferenceIs(dir, "") || preferenceIs(dir, "enabled\n") != (value == "enabled\n") ||
			preferenceIs(dir, "off\n") != (value == "off\n") {
			t.Fatal("不应混淆已启用、已禁用、未设置和损坏偏好")
		}
	}
	// A private parent alone is insufficient. Check a second ACE on a dummy file.
	account, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + account.User.Sid.String() + ")(A;;FR;;;SY)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil || windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil) != nil {
		t.Fatal("无法设置临时偏好测试权限")
	}
	if privatePath(file, false) {
		t.Fatal("接受了非私有后代文件")
	}
}

func TestNarrowClientWidth(t *testing.T) {
	for _, dpi := range []int32{96, 120, 144, 192} {
		for _, width := range []int32{0, 859, 960, 1040, 1179, 1180, 1280} {
			if narrowClient((width*dpi+95)/96, dpi) != (width >= 960 && width < 1180) {
				t.Fatalf("任务栏断点错误，宽度 %d，DPI %d", width, dpi)
			}
		}
	}
	if narrowClient(1024, 0) || narrowClient(-1, 96) {
		t.Fatal("未知窗口尺寸不能通过")
	}
}
