package workbench

import (
	"fmt"
	"golang.org/x/sys/unix"
)

func directoryID(name string) (string, error) {
	var s unix.Stat_t
	if err := unix.Stat(name, &s); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x-%x-%x-%x", s.Dev, s.Ino, s.Btim.Sec, s.Btim.Nsec), nil
}
