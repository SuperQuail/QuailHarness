package core

import (
	"os"
	"syscall"
)

const supportsAutomaticRead = true

func ordinaryEntry(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func ordinaryHandle(file *os.File, info os.FileInfo) bool {
	var data syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &data) == nil &&
		data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0 && (info.IsDir() || data.NumberOfLinks == 1)
}
