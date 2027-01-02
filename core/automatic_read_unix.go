//go:build unix

package core

import (
	"os"
	"syscall"
)

const supportsAutomaticRead = true

func ordinaryEntry(info os.FileInfo) bool {
	return info.IsDir() || info.Mode().IsRegular()
}

func ordinaryHandle(_ *os.File, info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Stat_t)
	return ok && (info.IsDir() || data.Nlink == 1)
}
