package proc

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var sandboxCreateRestrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")

// prepareSandbox requires both normal access and a grant to the per-run SID
// or Windows Restricted Code (needed for system startup). This also limits
// reads and can prevent DLL or Winsock initialization. Objects already writable
// by Restricted Code, NULL DACLs, brokers, inherited handles and network access
// are outside this boundary. This is not a path-based filesystem namespace.
// The launcher must limit handle inheritance and reap the whole process tree.
// Grant existing entries individually when requested. Kernel ACL updates do
// not propagate retrospectively; new children can inherit only this run's SID.
func prepareSandbox(s *Spec) (windows.Token, func(), error) {
	if s == nil || !s.Sandbox || !filepath.IsAbs(s.Root) {
		return 0, nil, errors.New("sandbox requires an absolute workspace root")
	}
	var id [4]uint32
	if err := binary.Read(rand.Reader, binary.LittleEndian, &id); err != nil {
		return 0, nil, err
	}
	sid, err := windows.StringToSid(fmt.Sprintf("S-1-5-21-%d-%d-%d-%d", id[0], id[1], id[2], id[3]))
	if err != nil {
		return 0, nil, err
	}
	token, err := sandboxToken(sid)
	if err != nil {
		return 0, nil, fmt.Errorf("sandbox token: %w", err)
	}
	var dirs []windows.Handle
	var temp string
	cleanup := sync.OnceFunc(func() {
		if err := token.Close(); err != nil {
			log.Printf("sandbox close token: %v", err)
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			h := dirs[i]
			if err := sandboxACL(h, sid, windows.REVOKE_ACCESS); err != nil {
				log.Printf("sandbox revoke %s: %v", sid, err)
			}
			windows.CloseHandle(h)
		}
		if temp != "" {
			if err := os.RemoveAll(temp); err != nil {
				log.Printf("sandbox remove temp: %v", err)
			}
		}
	})
	temp, err = sandboxTemp()
	if err != nil {
		cleanup()
		return 0, nil, err
	}
	for _, path := range []string{temp, s.Root} {
		h, err := sandboxDirectory(path)
		if err == nil {
			err = sandboxACL(h, sid, windows.GRANT_ACCESS)
			if err == nil {
				dirs = append(dirs, h)
			} else {
				windows.CloseHandle(h)
			}
		}
		if err != nil {
			cleanup()
			return 0, nil, fmt.Errorf("sandbox grant %q: %w", path, err)
		}
	}
	if s.Existing {
		if err := grantTree(s.Root, sid, true, &dirs); err != nil {
			cleanup()
			return 0, nil, err
		}
	}
	for _, grant := range s.Trusted {
		h, err := sandboxDirectory(grant.Path)
		if err == nil {
			var info windows.ByHandleFileInformation
			err = windows.GetFileInformationByHandle(h, &info)
			if err == nil && grant.Identity != fmt.Sprintf("%x-%x-%x-%x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow, info.CreationTime.Nanoseconds()) {
				err = os.ErrPermission
			}
			if err == nil {
				err = sandboxACLMode(h, sid, windows.GRANT_ACCESS, grant.Write)
			}
			if err != nil {
				windows.CloseHandle(h)
			} else {
				dirs = append(dirs, h)
			}
		}
		if err == nil {
			err = grantTree(grant.Path, sid, grant.Write, &dirs)
		}
		if err != nil {
			cleanup()
			return 0, nil, err
		}
	}
	env := s.Env
	if s.WindowsSandboxEnv != nil {
		env = s.WindowsSandboxEnv(temp)
	}
	if env == nil {
		env = os.Environ()
	}
	filtered := make([]string, 0, len(env)+2)
	for _, item := range env {
		key, _, _ := strings.Cut(item, "=")
		if !strings.EqualFold(key, "TEMP") && !strings.EqualFold(key, "TMP") {
			filtered = append(filtered, item)
		}
	}
	s.Env = append(filtered, "TEMP="+temp, "TMP="+temp)
	return token, cleanup, nil
}

// Create with a protected DACL even when the host temp directory is shared.
func sandboxTemp() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)")
	if err != nil {
		return "", err
	}
	path := filepath.Join(os.TempDir(), "quail-sandbox-"+rand.Text())
	if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 {
		return "", errors.New("sandbox requires a local temporary directory")
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(name, &sa); err != nil {
		return "", err
	}
	return path, nil
}

func sandboxToken(sid *windows.SID) (windows.Token, error) {
	var parent, token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &parent); err != nil {
		return 0, err
	}
	defer parent.Close()
	if err := sandboxCreateRestrictedToken.Find(); err != nil {
		return 0, err
	}
	// WRITE_RESTRICTED alone allowed DeleteFile on a sibling in a real
	// child process. Require the second access check for all access masks.
	// A restricting SID cannot be scoped to registry reads. Adding Users
	// for Winsock would also admit filesystem grants to Users. On Go 1.26,
	// failed net initialization can leave new file descriptors classified
	// as sockets, so os.WriteFile may create/truncate a file and fail with
	// WSANOTINITIALISED even when the directory grant worked.
	const disableMaxPrivilege = 1
	code, err := windows.CreateWellKnownSid(windows.WinRestrictedCodeSid)
	if err != nil {
		return 0, err
	}
	restrict := [...]windows.SIDAndAttributes{{Sid: sid}, {Sid: code}}
	ok, _, err := sandboxCreateRestrictedToken.Call(uintptr(parent), disableMaxPrivilege,
		0, 0, 0, 0, uintptr(len(restrict)), uintptr(unsafe.Pointer(&restrict)), uintptr(unsafe.Pointer(&token)))
	if ok == 0 {
		return 0, err
	}
	if restricted, err := token.IsRestricted(); err != nil || !restricted {
		token.Close()
		return 0, errors.Join(errors.New("expected a restricted primary token"), err)
	}
	return token, nil
}

func sandboxDirectory(path string) (windows.Handle, error) {
	path = filepath.Clean(path)
	if len(filepath.VolumeName(path)) != 2 || filepath.Dir(path) == path {
		return 0, errors.New("expected a local subdirectory")
	}
	volume, err := windows.UTF16PtrFromString(filepath.VolumeName(path) + `\`)
	if err != nil || windows.GetDriveType(volume) != windows.DRIVE_FIXED {
		return 0, errors.New("sandbox requires a fixed local drive")
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(name, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	var flags uint32
	if err = windows.GetFileInformationByHandle(h, &info); err == nil {
		err = windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0)
	}
	if err == nil && (flags&windows.FILE_PERSISTENT_ACLS == 0 || info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != windows.FILE_ATTRIBUTE_DIRECTORY) {
		err = errors.New("sandbox requires a non-reparse directory with persistent ACLs")
	}
	if err == nil {
		buf := make([]uint16, len(path)+5)
		var n uint32
		n, err = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err == nil && (n >= uint32(len(buf)) || !strings.EqualFold(windows.UTF16ToString(buf), `\\?\`+path)) {
			err = errors.New("sandbox directory resolves to a different path")
		}
	}
	if err != nil {
		windows.CloseHandle(h)
		return 0, err
	}
	return h, nil
}

// Serialize read/modify/write across runner processes. Windows mutexes are
// owned by the waiting OS thread. Other ACL editors must coordinate separately.
func sandboxACL(h windows.Handle, sid *windows.SID, mode windows.ACCESS_MODE) error {
	return sandboxACLMode(h, sid, mode, true)
}

func sandboxACLMode(h windows.Handle, sid *windows.SID, mode windows.ACCESS_MODE, write bool) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(fmt.Sprintf(`Global\QuailHarness-ACL-%x-%x-%x`, info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow))
	if err != nil {
		return err
	}
	mutex, err := windows.CreateMutex(nil, false, name)
	if err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return err
	}
	defer windows.CloseHandle(mutex)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	status, err := windows.WaitForSingleObject(mutex, 10000)
	if err != nil || (status != windows.WAIT_OBJECT_0 && status != windows.WAIT_ABANDONED) {
		return errors.Join(errors.New("sandbox ACL lock unavailable"), err)
	}
	defer windows.ReleaseMutex(mutex)
	// SetKernelObjectSecurity avoids SetSecurityInfo's recursive propagation.
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	old, defaulted, err := sd.DACL()
	if err != nil || old == nil {
		return errors.Join(errors.New("sandbox requires an existing DACL"), err)
	}
	rights := windows.ACCESS_MASK(windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE)
	if write {
		rights |= windows.FILE_GENERIC_WRITE | windows.DELETE
	}
	entry := windows.EXPLICIT_ACCESS{
		AccessPermissions: rights,
		AccessMode:        mode,
		Inheritance:       windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE,
		Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)},
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		entry.Inheritance = 0
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{entry}, old)
	runtime.KeepAlive(sid)
	if err != nil {
		return err
	}
	out, err := sd.ToAbsolute()
	if err != nil {
		return err
	}
	if err := out.SetDACL(acl, true, defaulted); err != nil {
		return err
	}
	// A kernel DACL write clears the inherited marker unless the matching
	// request bit accompanies it. Preserve the existing inheritance policy
	// on both grant and revoke, without propagating grants to descendants.
	flags, _, err := sd.Control()
	if err != nil {
		return err
	}
	if flags&windows.SE_DACL_AUTO_INHERITED != 0 {
		const inherited = windows.SE_DACL_AUTO_INHERITED | windows.SE_DACL_AUTO_INHERIT_REQ
		if err := out.SetControl(inherited, inherited); err != nil {
			return err
		}
	}
	return windows.SetKernelObjectSecurity(h, windows.DACL_SECURITY_INFORMATION, out)
}
