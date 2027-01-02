//go:build !windows

package hostexec

import "os/exec"

func background(cmd *exec.Cmd) *exec.Cmd { return cmd }
