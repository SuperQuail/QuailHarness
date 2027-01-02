package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// MkdirTemp's mode alone does not establish a private DACL on Windows.
// Create a new object with inheritable access for this user from the outset.
func privateRoot(parent string) string {
	stage = "创建当前用户专用的临时目录"
	account, err := windows.GetCurrentProcessToken().GetTokenUser()
	check(err == nil)
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + account.User.Sid.String() + ")")
	check(err == nil)
	var sa windows.SecurityAttributes
	sa.Length, sa.SecurityDescriptor = uint32(unsafe.Sizeof(sa)), sd
	dir := filepath.Join(parent, "qh-live-"+rand.Text())
	check(windows.CreateDirectory(wide(dir), &sa) == nil)
	if !privatePath(dir, true) {
		os.Remove(dir) // only the empty directory just created
		panic(stage)
	}
	return dir
}

func privatePath(path string, directory bool) bool {
	h, err := windows.CreateFile(wide(path), windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		(info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != directory {
		return false
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	account, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(account.User.Sid) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		return false
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if windows.GetAce(acl, 0, &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
		return false
	}
	const inherit = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	const full = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff
	flags := ace.Header.AceFlags &^ windows.INHERITED_ACE
	return ace.Mask == full && (flags == inherit || !directory && flags == 0) &&
		account.User.Sid.Equals((*windows.SID)(unsafe.Pointer(&ace.SidStart)))
}

// Absence is distinct from an empty, unreadable or malformed file. Never
// consult the caller's settings, the UI's local storage or global SSH files.
func preferenceIs(dir, want string) bool {
	state := filepath.Join(dir, "state")
	settings := filepath.Join(state, "settings")
	if !privatePath(dir, true) || !privatePath(state, true) || !privatePath(settings, true) {
		return false
	}
	path := filepath.Join(settings, "desktop-ssh")
	info, err := os.Lstat(path)
	if want == "" {
		return os.IsNotExist(err)
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(want)) || !privatePath(path, false) {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && string(data) == want
}
