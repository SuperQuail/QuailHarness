package app

import (
	"errors"
	"io/fs"
	"syscall"
)

// This is written to the local tool_calls record only. Even a wrapped
// PathError can quote a private directory, an argument or a credential.
type commandDiagnostic struct {
	Code        string
	Cause       string `json:",omitempty"`
	SystemError uint64 `json:",omitempty"`
}

func diagnoseCommand(err error) *commandDiagnostic {
	d := &commandDiagnostic{Code: publicError(err)}
	var n syscall.Errno
	if errors.As(err, &n) {
		d.SystemError = uint64(n)
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		d.Cause = "access_denied"
	case errors.Is(err, fs.ErrNotExist):
		d.Cause = "missing_path"
	case errors.Is(err, fs.ErrInvalid):
		d.Cause = "invalid_argument"
	case errors.Is(err, fs.ErrClosed):
		d.Cause = "closed"
	}
	return d
}
