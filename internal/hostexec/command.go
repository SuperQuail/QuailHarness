// Package hostexec prepares non-interactive host commands for background use.
package hostexec

import (
	"context"
	"os/exec"
)

func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	return background(exec.CommandContext(ctx, name, args...))
}

func Command(name string, args ...string) *exec.Cmd {
	return background(exec.Command(name, args...))
}
