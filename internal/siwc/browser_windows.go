package siwc

import "golang.org/x/sys/windows"

// ShellExecute uses the registered HTTPS handler without cmd.exe interpreting
// the query string. In particular, '&' must remain a parameter separator.
func systemBrowser(target string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return ErrBrowser
	}
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}
