//go:build unix

package app

import (
	"errors"
	"os"

	"github.com/superquail/quailharness/core"
	"golang.org/x/sys/unix"
)

func lockRollbackFile(f *os.File) error {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return core.ErrBusy
	}
	return err
}
