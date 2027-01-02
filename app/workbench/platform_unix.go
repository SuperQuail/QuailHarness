//go:build unix

package workbench

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func lockFile(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }

func replace(temp, dest string) error {
	d, err := os.Open(filepath.Dir(dest))
	if err != nil {
		return err
	}
	defer d.Close()
	if err = os.Rename(temp, dest); err != nil {
		return err
	}
	if err = d.Sync(); err != nil {
		return &syncError{err}
	}
	return nil
}
