package workbench

import (
	"fmt"
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Elevated Windows runners can create files owned by the Administrators group.
// Model a desktop user's files in this test process only. Keep the application's
// owner and ACL checks intact, including for files created by child tests.
func TestMain(m *testing.M) {
	if windows.GetCurrentProcessToken().IsElevated() {
		if err := useTestUserAsOwner(); err != nil {
			fmt.Fprintln(os.Stderr, "set default owner for workbench test files:", err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

func useTestUserAsOwner() error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT, &token); err != nil {
		return err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	// TOKEN_OWNER consists of one pointer to the owner's SID.
	owner := user.User.Sid
	return windows.SetTokenInformation(token, windows.TokenOwner, (*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner)))
}
