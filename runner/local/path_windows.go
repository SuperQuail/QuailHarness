package local

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	winreg "golang.org/x/sys/windows/registry"
)

// Read the final path from the handle. Windows package managers such as uv
// use junctions which do not always allow reading the reparse point itself.
func resolvedSearchPath(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err == nil && n >= uint32(len(buf)) {
		buf = make([]uint16, n+1)
		n, err = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	}
	if err != nil {
		return "", err
	}
	if n >= uint32(len(buf)) {
		return "", os.ErrInvalid
	}
	real := strings.TrimPrefix(windows.UTF16ToString(buf[:n]), `\\?\`)
	if !validDirectoryName(real) {
		return "", os.ErrInvalid
	}
	return real, nil
}

// Keep UNC and mapped network directories out of automatic discovery.
func localVolume(path string) bool {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 {
		return false
	}
	name, err := windows.UTF16PtrFromString(volume + "\\")
	return err == nil && windows.GetDriveType(name) == windows.DRIVE_FIXED
}

// A long-lived GUI still has its original PATH after an installer updates
// the machine or user PATH. Re-read both when composing a new search list.
func hostPathLists() []string {
	lists := []string{os.Getenv("PATH")}
	for _, entry := range []struct {
		key  winreg.Key
		path string
	}{
		{winreg.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
		{winreg.CURRENT_USER, `Environment`},
	} {
		key, err := winreg.OpenKey(entry.key, entry.path, winreg.QUERY_VALUE)
		if err != nil {
			continue
		}
		value, kind, err := key.GetStringValue("Path")
		key.Close()
		if err == nil && kind == winreg.EXPAND_SZ {
			value, err = winreg.ExpandString(value)
		}
		if err == nil {
			lists = append(lists, value)
		}
	}
	return lists
}
