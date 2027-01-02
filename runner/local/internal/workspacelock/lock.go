// Package workspacelock uses nonblocking OS locks released on process exit.
package workspacelock

import (
	"os"

	"github.com/superquail/quailharness/core"
)

// Try returns immediately so a waiting launch cannot prevent job_stop or Close.
func Try(path string) (func(), error) {
	return try(path, false)
}

// TryShared coexists with other shared holders, excluding Try.
func TryShared(path string) (func(), error) {
	return try(path, true)
}

func try(path string, shared bool) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	pinned, statErr := f.Stat()
	if err != nil || statErr != nil || !info.Mode().IsRegular() || !os.SameFile(info, pinned) {
		f.Close()
		return nil, core.ErrDenied
	}
	busy, err := lock(f, shared)
	if busy {
		err = core.ErrConflict
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
