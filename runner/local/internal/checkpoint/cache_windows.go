package checkpoint

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func changeTime(f *os.File, _ os.FileInfo) int64 {
	// FILE_BASIC_INFO.ChangeTime is updated on metadata changes as well as
	// writes. LastWriteTime alone can be restored by an editor.
	var basic struct {
		Created, Access, Write, Change windows.Filetime
		Attributes, Padding            uint32
	}
	err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic)))
	if err != nil {
		return 0
	}
	return basic.Change.Nanoseconds()
}
