// Package proc provides platform-specific process ownership for the local runner.
package proc

import (
	"errors"
	"io"
)

var ErrSandboxUnavailable = errors.New("proc: sandbox unavailable")

// DirectoryAccess is bound to a particular filesystem object by the host.
type DirectoryAccess struct {
	Path, Identity string
	Write          bool
}

type Spec struct {
	// Populate existing workspace descendants on Windows with the job SID.
	Existing       bool
	Trusted        []DirectoryAccess
	CheckStart     func() error
	Argv           []string
	Dir, Root      string
	Env            []string
	Stdout, Stderr io.Writer
	TTY, Sandbox   bool
	// Windows batch scripts require cmd.exe quoting, not the CRT argv rules.
	WindowsCmdLine string
	// The restricted token can access its own private temp directory, but
	// not necessarily a directory created before the token's ACL grant.
	WindowsSandboxEnv func(temp string) []string
}

// Process has one Wait caller. Nonzero exits return the exit code and nil.
// A Wait error means termination could not be confirmed. Stop is idempotent
// and safe to call concurrently with Wait, Write and other Stop calls.
type Process interface {
	Wait() (int, error)
	Stop() error
	Write([]byte) (int, error)
}
