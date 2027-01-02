package store

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func singleLink(path string, info os.FileInfo) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var attrs windows.ByHandleFileInformation
	current, err := f.Stat()
	return err == nil && os.SameFile(info, current) &&
		windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &attrs) == nil &&
		attrs.NumberOfLinks == 1 && attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func tryLock(f *os.File) error { return lockFile(f, true) }
func lockFile(f *os.File, exclusive bool) error {
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		flags,
		0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrBusy
	}
	return err
}
