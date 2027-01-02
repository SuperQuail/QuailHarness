package providerhttp

import (
	"errors"
	"net/http"
	"net/url"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	getUserProxy = windows.NewLazySystemDLL("winhttp.dll").NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	globalFree   = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

func proxyForRequest(req *http.Request) (*url.URL, error) {
	return resolve(req.URL, currentProxy)
}

// WinHTTP returns the active connection's current-user settings. Read just
// the manual proxy and exceptions, without downloading a PAC or probing WPAD.
func currentProxy() (manualProxy, error) {
	// WINHTTP_CURRENT_USER_IE_PROXY_CONFIG. Each non-null string is owned
	// by the caller and must be released using GlobalFree.
	var cfg struct {
		autoDetect         uint32
		pac, proxy, bypass *uint16
	}
	ok, _, err := getUserProxy.Call(uintptr(unsafe.Pointer(&cfg)))
	if ok == 0 {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return manualProxy{}, nil
		}
		return manualProxy{}, ErrProxy
	}
	for _, ptr := range []*uint16{cfg.pac, cfg.proxy, cfg.bypass} {
		if ptr != nil {
			defer globalFree.Call(uintptr(unsafe.Pointer(ptr)))
		}
	}
	return manualProxy{server: windows.UTF16PtrToString(cfg.proxy), bypass: windows.UTF16PtrToString(cfg.bypass)}, nil
}
