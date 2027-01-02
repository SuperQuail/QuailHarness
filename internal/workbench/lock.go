//go:build !windows

package workbench

import (
	"errors"
	"os"
	"path/filepath"
)

// Manager holds its own OS lock for the lifetime of the host. Never change
// permissions on an unrelated existing directory passed by mistake.
func privateDir(dir string) error {
	if dir == "" {
		return errors.New("缺少专用目录")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("无效状态目录")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		if f, err := os.Lstat(filepath.Join(dir, "workbench.lock")); err != nil || !f.Mode().IsRegular() {
			return errors.New("需要空目录或已有工作台状态目录")
		}
	}
	return protect(dir)
}
