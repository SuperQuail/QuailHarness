//go:build !android

package local

import "github.com/superquail/quailharness/runner/local/internal/proc"

// SandboxAvailable reports whether this workspace can run sandboxed commands.
func (r *Runner) SandboxAvailable() bool { return proc.SandboxAvailable(r.cfg.Root) }
