//go:build !windows

package siwc

import (
	"os/exec"
	"runtime"
)

func systemBrowser(target string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("/usr/bin/open", target).Run()
	}
	if _, err := exec.LookPath("xdg-open"); err == nil {
		return exec.Command("xdg-open", target).Run()
	}
	return exec.Command("gio", "open", target).Run()
}
