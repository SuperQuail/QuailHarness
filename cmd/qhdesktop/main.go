//go:build windows

// Command qhdesktop is the QuailHarness desktop entry. One process serves the
// trusted React workbench on loopback and shows it in native WebView2 windows:
// a main window plus a single reusable settings window. No service, tray icon
// or autostart survives the main window.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/superquail/quailharness/internal/native"
	"github.com/superquail/quailharness/internal/startuptrace"
	"github.com/superquail/quailharness/internal/workbench"
	"github.com/superquail/quailharness/runner/ssh"
)

func init() { runtime.LockOSThread() }

func main() {
	ssh.RunAskpass()
	startuptrace.Mark("process_start")
	err := run()
	startuptrace.Mark("shutdown")
	if err != nil {
		report(err)
		os.Exit(1)
	}
}

// report shows a fatal message where someone can read it. A GUI-subsystem exe
// started from Explorer has no console, so it falls back to a message box.
func report(err error) {
	fmt.Fprintln(os.Stderr, "启动失败："+err.Error())
	if _, statErr := os.Stderr.Stat(); statErr == nil {
		return
	}
	text, convErr := windows.UTF16PtrFromString(err.Error())
	title, titleErr := windows.UTF16PtrFromString("QuailHarness 启动失败")
	if convErr != nil || titleErr != nil {
		return
	}
	_, _ = windows.MessageBox(0, text, title, windows.MB_OK|windows.MB_ICONERROR)
}

func run() error {
	base, err := os.UserConfigDir()
	if err != nil {
		return errors.New("无法定位专用数据目录")
	}
	var o workbench.Options
	var dataDir, profileDir string
	var readOnly bool
	flag.StringVar(&dataDir, "data", filepath.Join(base, "QuailHarness", "workbench"), "专用私有状态目录")
	flag.StringVar(&profileDir, "webview-data", "", "WebView2 用户数据目录，默认与专用状态目录同级")
	flag.StringVar(&o.Dist, "dist", "dist", "可信 React 构建目录（未嵌入前端时使用）")
	flag.BoolVar(&o.Demo, "demo", false, "使用离线演示模型，仍访问真实工作区")
	flag.BoolVar(&readOnly, "read-only", false, "将本次桌面端限制为工作区只读")
	flag.BoolVar(&o.Write, "write", false, "将本次桌面端限制为工作区读写")
	flag.BoolVar(&o.SSH, "ssh", false, "本次启动启用 SSH，仍须确认目录与模型授权")
	flag.BoolVar(&o.DisableSSH, "no-ssh", false, "禁止本次桌面运行启用 SSH")
	flag.BoolVar(&o.AutoApprove, "auto-approve", false, "将本次桌面端的可选上限限制为自动审批")
	flag.BoolVar(&o.FullAccess, "full-access", false, "允许在本地会话中选择完全权限")
	flag.Parse()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "ssh" && !o.SSH {
			o.DisableSSH = true
		}
	})
	if o.DisableSSH && o.SSH {
		return errors.New("SSH 启动参数冲突")
	}
	if readOnly && (o.Write || o.AutoApprove || o.FullAccess) || o.AutoApprove && o.FullAccess {
		return errors.New("访问模式启动参数冲突，请只指定一个上限")
	}
	o.DataDir = dataDir
	if o.Assets, err = embeddedAssets(); err != nil {
		return errors.New("无法读取内置前端")
	}
	if o.SSHRunners, err = embeddedRunners(); err != nil {
		return errors.New("无法读取内置 Linux Runner")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shell, err := native.New(native.Config{DataDir: o.DataDir, ProfileDir: profileDir, OnMainClose: stop})
	if errors.Is(err, native.ErrAlreadyRunning) {
		return nil
	}
	if err != nil {
		return errors.New("无法初始化桌面窗口，请检查专用状态目录")
	}
	defer shell.ReleaseInstance()
	startuptrace.Mark("native_ready")
	o.Window = (&native.Controller{Surface: shell}).Window
	o.ExitDecision = shell.ExitDecision
	// Expose the desktop picker. Session defaults still come from preferences.
	o.DesktopPermissions = !readOnly
	// The folder picker is reachable only from an explicit click in the
	// trusted page; the host never opens it by itself.
	o.PickDirectory = shell.PickDirectory
	o.CaptureAudio = shell.CaptureAudio
	stopUpdates := enableUpdates(ctx, &o, shell)
	defer stopUpdates()

	if o.Demo {
		fmt.Fprintln(os.Stderr, "【离线演示模型】使用真实工作区与工具")
	} else {
		fmt.Fprintln(os.Stderr, "真实供应商模式，工作区内容可能发送至模型")
	}

	return runDesktop(ctx, stop, shell, func(launch func(string) error) error {
		return workbench.Serve(ctx, o, launch)
	})
}

type desktopWindow interface {
	Attach(string) error
	Run() error
	Shutdown()
}

// The protected listener is the only launch signal. Hand it directly to the
// locked OS thread, without waiting for settings, Bot or workspace recovery.
// Acknowledge attachment before Serve can tear down the listener and its lock.
func runDesktop(ctx context.Context, stop context.CancelFunc, shell desktopWindow, serve func(func(string) error) error) error {
	ready := make(chan string)
	attached := make(chan error)
	returned := make(chan struct{})
	served := make(chan struct{})
	var serveErr error
	go func() {
		defer close(served)
		opened := false
		serveErr = serve(func(url string) error {
			select {
			case ready <- url:
				err := <-attached
				opened = err == nil
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if opened {
			select {
			case <-returned:
			default:
				shell.Shutdown()
			}
		}
	}()

	select {
	case url := <-ready:
		// The secret loopback URL stays in memory; it is never logged.
		err := ctx.Err()
		if err == nil {
			err = shell.Attach(url)
		}
		attached <- err
		if err != nil {
			stop()
			<-served
			return errors.New("无法打开工作台窗口")
		}
	case <-served:
		return errors.New("工作台未启动，请检查数据目录、前端资源和模型配置")
	}
	runErr := shell.Run()
	close(returned)
	stop()
	<-served
	if serveErr != nil || runErr != nil {
		return errors.New("工作台或桌面窗口异常停止")
	}
	return nil
}
