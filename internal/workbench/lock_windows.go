package workbench

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Inspect all entries before any repair. Healthy trees need only one pass.
func privateDir(dir string) error {
	if dir == "" {
		return errors.New("缺少专用目录")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	p := newPrivateACL(user.User.Sid.String())
	if err := p.inspect(dir, true, false); err != nil || !p.dirty {
		return err
	}
	return p.inspect(dir, false, true)
}

type privateACL struct {
	sid                 *windows.SID
	root, protectedFile string
	dirty               bool
}

func newPrivateACL(sid string) privateACL {
	user, _ := windows.StringToSid(sid)
	return privateACL{sid: user,
		root:          "D:PAI(A;OICI;FA;;;" + sid + ")",
		protectedFile: "D:PAI(A;;FA;;;" + sid + ")"}
}

func privateTreeMatches(dir, sid string) bool {
	p := newPrivateACL(sid)
	return p.inspect(dir, false, false) == nil && !p.dirty
}

// Pin each directory without delete sharing. Resolve single components
// relative to verified handles, including the ancestors of a new directory.
func (p *privateACL) inspect(dir string, create, repair bool) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(abs)
	if len(volume) != 2 || volume[1] != ':' || len(abs) <= len(volume)+1 {
		return fs.ErrPermission
	}
	name, err := windows.UTF16PtrFromString(volume + `\`)
	if err != nil {
		return err
	}
	parent, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(parent)
	parts := strings.Split(abs[len(volume)+1:], `\`)
	for i, part := range parts {
		last := i == len(parts)-1
		access := uint32(windows.FILE_READ_ATTRIBUTES)
		if last {
			access = privateAccess(true, repair)
		}
		h, err := openPrivateChild(parent, part, access, true, create)
		if err != nil {
			return err
		}
		if last {
			return p.walk(h, true, repair)
		}
		defer windows.CloseHandle(h)
		parent = h
	}
	return fs.ErrPermission
}

func privateAccess(directory, repair bool) uint32 {
	access := uint32(windows.READ_CONTROL | windows.FILE_READ_ATTRIBUTES)
	if repair {
		access |= windows.WRITE_DAC
	}
	if directory {
		access |= windows.FILE_LIST_DIRECTORY
	}
	return access
}

func openPrivateChild(parent windows.Handle, name string, access uint32, directory, create bool) (windows.Handle, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `\/:`) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return 0, fs.ErrPermission
	}
	u, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: parent, ObjectName: u, Attributes: windows.OBJ_DONT_REPARSE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	disposition := uint32(windows.FILE_OPEN)
	if create {
		disposition = windows.FILE_OPEN_IF
	}
	options := uint32(windows.FILE_OPEN_REPARSE_POINT | windows.FILE_SYNCHRONOUS_IO_NONALERT)
	if directory {
		options |= windows.FILE_DIRECTORY_FILE
	} else {
		options |= windows.FILE_NON_DIRECTORY_FILE
	}
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, access|windows.SYNCHRONIZE, &oa, &status, nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, disposition, options, 0, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !directory && info.NumberOfLinks != 1 {
		windows.CloseHandle(h)
		return 0, fs.ErrPermission
	}
	return h, nil
}

func (p *privateACL) walk(h windows.Handle, root, repair bool) error {
	f := os.NewFile(uintptr(h), "state directory")
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return err
	}
	if root && len(entries) > 0 {
		known := false
		for _, d := range entries {
			if d.Name() == "workbench.lock" && d.Type().IsRegular() {
				known = true
				break
			}
		}
		if !known {
			return errors.New("需要空目录或已有工作台状态目录")
		}
	}
	if err := p.check(h, true, root, repair, root && len(entries) == 0); err != nil {
		return err
	}
	for _, d := range entries {
		if !d.IsDir() && !d.Type().IsRegular() {
			return fs.ErrPermission
		}
		child, err := openPrivateChild(h, d.Name(), privateAccess(d.IsDir(), repair), d.IsDir(), false)
		if err != nil {
			return err
		}
		if d.IsDir() {
			err = p.walk(child, false, repair)
		} else {
			err = p.check(child, false, false, repair, false)
			windows.CloseHandle(child)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *privateACL) check(h windows.Handle, directory, root, repair, emptyRoot bool) error {
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || p.sid == nil || !owner.Equals(p.sid) {
		return fs.ErrPermission
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return fs.ErrPermission
	}
	control, _, err := sd.Control()
	if err != nil {
		return err
	}
	protected := control&windows.SE_DACL_PROTECTED != 0
	// Only a single user allow ACE with exact inheritance qualifies. Check
	// the binary descriptor directly to avoid string conversions per file.
	const children = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	const full = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff
	const modify = windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.FILE_GENERIC_EXECUTE | windows.DELETE
	var self, groups windows.ACCESS_MASK
	for i := range acl.AceCount {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, uint32(i), &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return fs.ErrPermission
		}
		flags := ace.Header.AceFlags
		if flags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.IsValid() || int(ace.Header.AceSize) != int(unsafe.Offsetof(ace.SidStart))+sid.Len() {
			return fs.ErrPermission
		}
		if !p.sid.Equals(sid) {
			// Some volumes grant Modify through a group, with no user ACE.
			// Count only grants that actually apply to this caller.
			if !protected && ace.Mask&modify == modify {
				member, err := windows.Token(0).IsMember(sid)
				if err != nil {
					return err
				}
				if member {
					groups |= ace.Mask
				}
			}
			continue
		}
		self |= ace.Mask
		if acl.AceCount == 1 && (ace.Mask == full || ace.Mask == modify) &&
			(protected && (flags == children || !directory && flags == 0) ||
				!root && !protected && (directory && flags == children|windows.INHERITED_ACE || !directory && flags == windows.INHERITED_ACE)) {
			return nil
		}
	}
	// Ownership alone allows WRITE_DAC even on a read-only child. Never
	// use it to defeat an explicit or inherited restriction. Only a fresh
	// empty root may be initialized from a writable group default.
	if self != 0 && self&modify != modify || (self|groups)&modify != modify {
		return fs.ErrPermission
	}
	if !repair {
		p.dirty = true
		return nil
	}
	want := p.protectedFile
	if directory {
		want = p.root
	}
	if self&full != full && !(emptyRoot && self == 0 && !protected) {
		// Existing group-writable state must not gain WRITE_OWNER, WRITE_DAC
		// or DELETE_CHILD when isolating the account from other users.
		want = strings.Replace(want, ";FA;", ";0x1301bf;", 1)
	}
	out, err := windows.SecurityDescriptorFromString(want)
	if err != nil {
		return err
	}
	const inherit = windows.SE_DACL_AUTO_INHERITED | windows.SE_DACL_AUTO_INHERIT_REQ
	if err := out.SetControl(inherit, inherit); err != nil {
		return err
	}
	// SetKernelObjectSecurity touches only this pinned object. Verify on the
	// same handle, including both inheritance flags on every directory.
	if err := windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION, out); err != nil {
		return err
	}
	verify := *p
	verify.dirty = false
	if err := verify.check(h, directory, root, false, false); err != nil || verify.dirty {
		return fs.ErrPermission
	}
	return nil
}
