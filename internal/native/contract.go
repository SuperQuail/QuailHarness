// Package native hosts the trusted loopback workbench client inside real
// desktop windows: one main window and one reusable settings window, both in
// the same process. Nothing stays resident after the main window closes.
package native

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ErrInvalid rejects any window request outside the allow-listed contract.
var ErrInvalid = errors.New("不支持的窗口操作")

// sections are the only settings pages a request may bring to the front.
var sections = []string{"general", "context", "model", "voice", "agent", "environment", "platform"}

// Section validates one settings page name. An empty name opens the first page.
func Section(name string) (string, error) {
	if name == "" {
		return sections[0], nil
	}
	for _, s := range sections {
		if name == s {
			return s, nil
		}
	}
	return "", ErrInvalid
}

var launchToken = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Entry derives both window URLs from the secret launch URL. The host keeps the
// token in the fragment, so only the route behind the token is added here.
func Entry(launch, section string) (main, settings string, err error) {
	u, err := url.Parse(launch)
	if err != nil || u.Scheme != "http" || u.Opaque != "" || u.User != nil || u.Path != "/" || u.RawQuery != "" || u.ForceQuery {
		return "", "", ErrInvalid
	}
	host, port, splitErr := net.SplitHostPort(u.Host)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if splitErr != nil || host != "127.0.0.1" || portErr != nil || n == 0 || port != strconv.FormatUint(n, 10) {
		return "", "", ErrInvalid
	}
	token, ok := strings.CutPrefix(u.Fragment, "workbench/")
	if !ok || !launchToken.MatchString(token) || launch != "http://"+u.Host+"/#workbench/"+token {
		return "", "", ErrInvalid
	}
	page, err := Section(section)
	if err != nil {
		return "", "", err
	}
	base := "http://" + u.Host + "/#workbench/" + token
	return base + "/native", base + "/native-settings/" + page, nil
}

// Surface is the whole window capability a workbench request may reach. Every
// action is explicit: nothing here opens a browser tab or another webview.
type Surface interface {
	CloseMain() error
	MinimiseMain() error
	MaximiseMain() error
	DragMain() error
	OpenSettings(section string) error
	CloseSettings() error
	MinimiseSettings() error
	MaximiseSettings() error
	DragSettings() error
}

// Controller maps the allow-listed workbench window actions onto the surface.
type Controller struct {
	Surface Surface
}

// Window is the only entry the workbench host calls for a window request.
func (c *Controller) Window(action, section string) error {
	if c == nil || c.Surface == nil {
		return ErrInvalid
	}
	switch action {
	case "main.close":
		return c.Surface.CloseMain()
	case "main.minimize":
		return c.Surface.MinimiseMain()
	case "main.maximize":
		return c.Surface.MaximiseMain()
	case "main.drag":
		return c.Surface.DragMain()
	case "settings.open":
		page, err := Section(section)
		if err != nil {
			return err
		}
		return c.Surface.OpenSettings(page)
	case "settings.close":
		return c.Surface.CloseSettings()
	case "settings.minimize":
		return c.Surface.MinimiseSettings()
	case "settings.maximize":
		return c.Surface.MaximiseSettings()
	case "settings.drag":
		return c.Surface.DragSettings()
	}
	return ErrInvalid
}
