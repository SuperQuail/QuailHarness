package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/superquail/quailharness/internal/workbench"
	"github.com/superquail/quailharness/runner/ssh"
)

func launch(url string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		c = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url)
	case "darwin":
		c = exec.Command("open", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}
func main() {
	ssh.RunAskpass()
	var o workbench.Options
	base, err := os.UserConfigDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法定位配置目录")
		os.Exit(1)
	}
	flag.StringVar(&o.DataDir, "data", filepath.Join(base, "QuailHarness", "workbench"), "专用私有状态目录")
	flag.StringVar(&o.Dist, "dist", "dist", "可信 React 构建目录")
	flag.BoolVar(&o.Demo, "demo", false, "使用离线演示模型，仍访问真实工作区")
	flag.BoolVar(&o.Write, "write", false, "允许工作区写入和沙箱终端")
	flag.BoolVar(&o.SSH, "ssh", false, "允许显式连接 SSH 工作区")
	flag.BoolVar(&o.AutoApprove, "auto-approve", false, "允许在本地会话中显式选择自动审批")
	flag.BoolVar(&o.FullAccess, "full-access", false, "允许在本地会话中显式选择完全权限")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if o.Demo {
		fmt.Fprintln(os.Stderr, "【离线演示模型】使用真实工作区与工具")
	} else if os.Getenv("QH_MODEL") == "" {
		fmt.Fprintln(os.Stderr, "未指定 QH_MODEL，请在设置页配置供应商和模型；保存后新会话立即生效")
	} else {
		fmt.Fprintln(os.Stderr, "真实供应商模式，工作区内容可能发送至模型")
	}
	if err := workbench.Serve(ctx, o, func(url string) error {
		if err := launch(url); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "工作台已启动，按 Ctrl+C 退出")
		return nil
	}); err != nil {
		fmt.Fprintln(os.Stderr, "启动失败，请检查私有目录锁、当前设置、React 构建及浏览器")
		os.Exit(1)
	}
}
