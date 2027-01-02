package ssh

import (
	"context"
	"io"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openLocalAgent(ctx context.Context) (io.ReadWriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Only the local Windows OpenSSH agent. Do not grant pipe impersonation.
	const pipe = `\\.\pipe\openssh-ssh-agent`
	name, err := windows.UTF16PtrFromString(pipe)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), pipe), nil
}

// Git for Windows emulates fork by creating another instance of ssh.exe
// before starting the native askpass helper. Verify that exact relationship.
func forkedSSHParent(parent, expected uint32) bool {
	child, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, parent)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(child)
	var info windows.PROCESS_BASIC_INFORMATION
	if windows.NtQueryInformationProcess(child, windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil) != nil || info.InheritedFromUniqueProcessId != uintptr(expected) {
		return false
	}
	original, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, expected)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(original)
	image := func(h windows.Handle) string {
		var buf [32768]uint16
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
			return ""
		}
		return windows.UTF16ToString(buf[:n])
	}
	path := image(original)
	return path != "" && strings.EqualFold(path, image(child))
}
