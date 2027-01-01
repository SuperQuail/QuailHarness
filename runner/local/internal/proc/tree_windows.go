package proc

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Apply transient grants only through verified handles. A directory junction,
// a multi-link file or a path redirected while walking must never cause an
// outside object to be made accessible. Never recursively propagate an ACL.
func grantTree(root string, sid *windows.SID, write bool, held *[]windows.Handle) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if path == root {
			return nil
		}
		skip := func() error {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || (!entry.IsDir() && !entry.Type().IsRegular()) {
			return skip()
		}
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		h, err := windows.CreateFile(name, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			// Inaccessible entries stay inaccessible. No broader fallback grant.
			if errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				return skip()
			}
			return err
		}
		pinned := false
		defer func() {
			if !pinned {
				windows.CloseHandle(h)
			}
		}()
		var info windows.ByHandleFileInformation
		if err = windows.GetFileInformationByHandle(h, &info); err != nil {
			return err
		}
		directory := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
		if directory != entry.IsDir() || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !directory && info.NumberOfLinks != 1 {
			return skip()
		}
		buf := make([]uint16, len(path)+6)
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil || n >= uint32(len(buf)) || !strings.EqualFold(windows.UTF16ToString(buf[:n]), "\\\\?\\"+path) {
			return skip()
		}
		if err := sandboxACLMode(h, sid, windows.GRANT_ACCESS, write); err != nil {
			return err
		}
		*held = append(*held, h)
		pinned = true
		return nil
	})
}
