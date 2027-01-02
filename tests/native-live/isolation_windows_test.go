package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestExecutable(t *testing.T) {
	repo := t.TempDir()
	cwd := filepath.Join(repo, "tests", "native-live")
	bin := filepath.Join(repo, "build", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if _, ok := executable(cwd, nil); ok {
		t.Fatal("接受了不存在的默认产物")
	}
	defaultExe := filepath.Join(bin, "QuailHarness.exe")
	custom := filepath.Join(repo, "QuailHarness.exe")
	wrong := filepath.Join(repo, "other.exe")
	for _, path := range []string{defaultExe, custom, wrong} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if path, ok := executable(cwd, nil); !ok || path != defaultExe {
		t.Fatal("默认路径错误")
	}
	if path, ok := executable(cwd, []string{"-exe", custom}); !ok || path != custom {
		t.Fatal("绝对路径错误")
	}
	for _, arg := range []string{"", "QuailHarness.exe", wrong, filepath.Join(cwd, "QuailHarness.exe")} {
		if _, ok := executable(cwd, []string{"-exe=" + arg}); ok {
			t.Fatal("接受了无效路径")
		}
	}
}

func TestPrivateEnvironment(t *testing.T) {
	t.Setenv("QH_API_KEY", "not-inherited")
	t.Setenv("HTTP_PROXY", "not-inherited")
	root = `F:\temporary folder`
	defer func() { root = "" }()
	block := environment()
	vars := map[string]string{}
	for len(block) > 1 {
		v := windows.UTF16ToString(block)
		k, value, ok := strings.Cut(v, "=")
		if !ok || strings.Contains(value, "not-inherited") {
			t.Fatal("环境未隔离")
		}
		vars[k] = value
		s, _ := windows.UTF16FromString(v)
		block = block[len(s):]
	}
	if len(block) != 1 || block[0] != 0 || vars["WEBVIEW2_USER_DATA_FOLDER"] != root+`\profile` {
		t.Fatal("环境块或配置目录错误")
	}
	if strings.Contains(vars["WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS"], "--remote-debugging") {
		t.Fatal("原生验收不应请求调试端口")
	}
	for _, k := range []string{"APPDATA", "LOCALAPPDATA", "HOME", "USERPROFILE", "TEMP", "TMP"} {
		if vars[k] != root {
			t.Fatal(k)
		}
	}
}

func TestRejectOutsideJob(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("本地监听失败")
	}
	defer listener.Close()
	job, err = windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal("创建 Job 失败")
	}
	defer windows.CloseHandle(job)
	p := listener.Addr().(*net.TCPAddr).Port
	pid := uint32(os.Getpid())
	if listenerPID(p) != pid || owner(p) != 0 || workbenchPort(pid) != 0 {
		t.Fatal("未拒绝 Job 外的本进程端口")
	}
	if listener.Close() != nil || listenerPID(p) != 0 {
		t.Fatal("未确认端口停止监听")
	}
}
