package native

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/w32"
	"golang.org/x/sys/windows"
)

// ErrAlreadyRunning means another desktop is starting or has been notified.
var ErrAlreadyRunning = errors.New("工作台已打开")

var (
	activateMessage = w32.RegisterWindowMessage(w32.MustStringToUTF16Ptr("QuailHarness.ActivateMain"))
	allowForeground = windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow")
)

// A manual-reset event elects one launcher and lets a second click during
// startup wait for a real window. The workbench still owns the directory lock.
type desktopInstance struct {
	class string
	ready windows.Handle
}

func claimDesktop(data string) (*desktopInstance, error) {
	root, err := filepath.Abs(data)
	if err != nil {
		return nil, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	if activateMessage == 0 {
		return nil, ErrInvalid
	}
	// Do not expose the data path in the window class or kernel namespace.
	key := user.User.Sid.String() + "\x00" + strings.ToUpper(root)
	class := fmt.Sprintf("QuailHarness.%x", sha256.Sum256([]byte(key)))
	ready, err := windows.CreateEvent(nil, 1, 0, w32.MustStringToUTF16Ptr(`Local\`+class))
	if err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return nil, err
	}
	instance := &desktopInstance{class: class, ready: ready}
	if err == nil {
		return instance, nil
	}
	defer windows.CloseHandle(ready)
	if err := instance.activate(5000); err != nil {
		return nil, err
	}
	return nil, ErrAlreadyRunning
}

func (d *desktopInstance) activate(timeoutMS uint32) error {
	status, err := windows.WaitForSingleObject(d.ready, timeoutMS)
	if err != nil {
		return err
	}
	if status == uint32(windows.WAIT_TIMEOUT) {
		// A slow first launch will show its own window or report its own
		// startup failure. Don't stack a second error dialog on top.
		return nil
	}
	// Both windows use the same per-instance class. Either can dispatch the
	// request on the UI thread. Never send paths, command lines or host URLs.
	hwnd := w32.FindWindowW(w32.MustStringToUTF16Ptr(d.class), nil)
	if hwnd == 0 {
		return ErrInvalid
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid); err != nil || pid == 0 {
		return ErrInvalid
	}
	// Explorer may have given this launcher the right to activate a window.
	// Pass it to just the owner. If refused, the owner can still flash.
	allowForeground.Call(uintptr(pid))
	if !w32.PostMessage(hwnd, activateMessage, 0, 0) {
		return ErrInvalid
	}
	return nil
}

func (s *Shell) handleActivation(_ uintptr, msg uint32, wParam, _ uintptr) (uintptr, bool) {
	// The main window is the first window shown by the shell.
	if msg == w32.WM_SHOWWINDOW && wParam != 0 {
		windows.SetEvent(s.instance.ready)
	}
	if msg != activateMessage {
		return 0, false
	}
	s.mu.Lock()
	main, closing := s.main, s.closing
	s.mu.Unlock()
	if main != nil && !closing {
		focusWindow(main)
	}
	return 0, true
}

// ReleaseInstance also covers host startup failures before the message loop.
func (s *Shell) ReleaseInstance() {
	if s.instance != nil {
		windows.CloseHandle(s.instance.ready)
		s.instance = nil
	}
}
