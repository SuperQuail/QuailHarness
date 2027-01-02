//go:build windows

package native

import (
	_ "embed"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/w32"

	"github.com/superquail/quailharness/internal/startuptrace"
)

const (
	mainWindowName     = "qh-main"
	settingsWindowName = "qh-settings"
	browserUserAgent   = "QuailHarness"
	// sectionEvent is dispatched into the already open settings page so a
	// second request switches pages without reloading the window.
	sectionEvent = "qh:section"
	// settingsHideEvent tells the open settings page that its native window
	// went away, so anything secret leaves the DOM immediately.
	settingsHideEvent = "qh:settings-hide"
)

//go:embed taskbar.ico
var taskbarIcon []byte

// ErrPickerBusy rejects a second folder picker while a native one is open.
var ErrPickerBusy = errors.New("已有一个文件夹选择框正在打开")

// settingsHideScript is a fixed literal: no path, token or other argument is
// ever interpolated into the script the settings page runs.
var settingsHideScript = "window.dispatchEvent(new Event(" + quote(settingsHideEvent) + "))"

// Config describes the desktop shell. The profile is separate from host state.
type Config struct {
	DataDir     string
	ProfileDir  string
	Title       string
	Width       int
	Height      int
	MinWidth    int
	MinHeight   int
	OnMainClose func()
}

// Shell owns the Wails application, its main window and its settings window.
type Shell struct {
	cfg        Config
	instance   *desktopInstance
	app        *application.App
	launch     string
	mu         sync.Mutex
	panelLock  sync.Mutex
	picker     sync.Mutex
	microphone sync.Mutex
	micKey     string
	updateKey  string
	updateJSON string
	main       *application.WebviewWindow
	panel      *application.WebviewWindow
	exitTicket string
	saveTicket string
	saveReply  chan bool
	closing    bool
	quit       sync.Once
}

// Resolve paths without touching the filesystem before privateDir takes the lock.
func profilePath(data, profile string) (string, error) {
	root, err := filepath.Abs(data)
	if err != nil {
		return "", ErrInvalid
	}
	if profile == "" {
		profile = root + ".webview2"
	}
	profile, err = filepath.Abs(profile)
	if err != nil {
		return "", ErrInvalid
	}
	if rel, err := filepath.Rel(root, profile); err == nil && filepath.IsLocal(rel) {
		return "", ErrInvalid
	}
	return profile, nil
}

// windowsOptions applies the browser process switch through Wails' native
// WebView2 configuration. Browser arguments belong to the shared WebView2
// environment, so the main and settings windows both use this exact user agent.
func windowsOptions(cfg Config) application.WindowsOptions {
	return application.WindowsOptions{
		WebviewUserDataPath: cfg.ProfileDir,
		AdditionalBrowserArgs: []string{
			"--user-agent=" + browserUserAgent,
		},
		// The main window owns the process lifetime.
		DisableQuitOnLastWindowClosed: true,
	}
}

// New builds the desktop application. No window exists until Attach is given
// the secret loopback URL, so a failed host start never shows a blank window.
func New(cfg Config) (*Shell, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("缺少专用数据目录")
	}
	profile, err := profilePath(cfg.DataDir, cfg.ProfileDir)
	if err != nil {
		return nil, err
	}
	cfg.ProfileDir = profile
	if cfg.Title == "" {
		cfg.Title = "QuailHarness"
	}
	if cfg.Width < 480 {
		cfg.Width = 1280
	}
	if cfg.Height < 400 {
		cfg.Height = 860
	}
	if cfg.MinWidth < 360 {
		cfg.MinWidth = 960
	}
	if cfg.MinHeight < 320 {
		cfg.MinHeight = 640
	}
	// The profile directory is only named here: it is created by WebView2 once
	// a window exists, after the workbench host already holds its state lock.
	// Creating it earlier would make the first privateDir check see a
	// non-empty directory without workbench.lock.
	// Errors only: the Wails runtime logs window URLs at debug level and the
	// loopback URL carries the session token.
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	instance, err := claimDesktop(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	s := &Shell{cfg: cfg, instance: instance}
	win := windowsOptions(cfg)
	win.WndClass = instance.class
	win.WndProcInterceptor = s.handleActivation
	s.app = application.New(application.Options{
		Name:        "QuailHarness",
		Icon:        taskbarIcon,
		Description: "QuailHarness 桌面工作台",
		Logger:      logger,
		LogLevel:    slog.LevelError,
		Windows:     win,
		// Never echo the runtime error text: it can carry the loopback URL.
		ErrorHandler: func(error) { note("窗口运行时报告错误，请重启桌面端") },
		OnShutdown: func() {
			s.mu.Lock()
			s.closing = true
			s.mu.Unlock()
		},
	})
	// OnCreate runs before NewWithOptions starts the native window, including
	// when the settings window is created after the message loop has started.
	s.app.Window.OnCreate(func(w application.Window) {
		syncMaximized := trackMaximized(w)
		for _, event := range []events.WindowEventType{events.Common.WindowMaximise, events.Common.WindowRestore, events.Common.WindowUnMaximise} {
			w.OnWindowEvent(event, func(*application.WindowEvent) { syncMaximized(false) })
		}
		w.OnWindowEvent(events.Windows.WebViewNavigationCompleted, func(*application.WindowEvent) {
			// Our loopback page does not import /wails/runtime.js. Release the
			// ExecJS queue after WebView2 finishes loading the React document.
			w.(*application.WebviewWindow).HandleMessage("wails:runtime:ready")
			w.ExecJS(navigationGuard)
			if script := s.microphoneScript(w); script != "" {
				w.ExecJS(script)
			}
			if script := s.updateScript(w); script != "" {
				w.ExecJS(script)
			}
			syncMaximized(true)
		})
		w.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
			event.Cancel()
			if w.Name() == settingsWindowName {
				// Alt+F4 must run the same validation as the settings close button.
				go w.ExecJS(closeRequestScript(""))
				return
			}
			go s.requestQuit(w.(*application.WebviewWindow))
		})
	})
	return s, nil
}

// Windows also reports restore during a normal resize. Read the actual state
// for keyboard and snap gestures, publishing only changes or a fresh document.
func trackMaximized(w application.Window) func(bool) {
	var mu sync.Mutex
	var maximized bool
	return func(reloaded bool) {
		mu.Lock()
		defer mu.Unlock()
		current := w.IsMaximised()
		if current == maximized && !reloaded {
			return
		}
		maximized = current
		w.ExecJS("document.documentElement.toggleAttribute('data-qh-maximized'," + strconv.FormatBool(current) + ");window.dispatchEvent(new Event('qh:maximized'))")
	}
}

// The loopback host restricts subresources and forms via CSP. Block top-level
// navigation and popup gestures in the trusted page as well.
const navigationGuard = `(() => {
  const cancel = e => e.preventDefault();
  window.navigation?.addEventListener('navigate', e => {
    if (!e.hashChange && e.navigationType !== 'reload') cancel(e);
  });
  for (const type of ['click', 'auxclick']) {
    addEventListener(type, e => {
      if (e.composedPath().some(n => n.matches?.('a[href],area[href]'))) cancel(e);
    }, true);
  }
  addEventListener('drop', cancel, true);
  addEventListener('submit', cancel, true);
  window.open = () => null;
})()`

// note writes a short operator message to stderr. Callers never pass the
// secret loopback URL or a token here.
func note(msg string) {
	_, _ = io.WriteString(os.Stderr, msg+"\n")
}

// Attach creates the main window for the loopback URL handed over by the
// in-process workbench host.
func (s *Shell) Attach(launch string) error {
	mainURL, _, err := Entry(launch, "")
	if err != nil {
		return err
	}
	opts := s.window(mainURL, s.cfg.Width, s.cfg.Height)
	opts.Name = mainWindowName
	w := s.app.Window.NewWithOptions(opts)
	s.mu.Lock()
	s.launch, s.main = launch, w
	s.mu.Unlock()
	// NewWithOptions queues the window until Run. Only WM_SHOWWINDOW is
	// evidence that Windows actually showed it. Never count the settings UI.
	if startuptrace.Enabled() {
		w.OnWindowEvent(events.Windows.WindowShow, func(*application.WindowEvent) {
			startuptrace.Mark("window_shown")
		})
		startuptrace.Mark("window_created")
	}
	return nil
}

// windowPermissions is the whole capability policy of one window. The map is
// never empty: on Windows an absent policy makes the backend grant every
// permission globally, so a window without entries would allow everything.
// Audio is captured by the native host, never by a WebView2 document.
func windowPermissions() map[application.PermissionType]application.Permission {
	return map[application.PermissionType]application.Permission{
		application.PermissionMicrophone:    application.PermissionDeny,
		application.PermissionCamera:        application.PermissionDeny,
		application.PermissionGeolocation:   application.PermissionDeny,
		application.PermissionNotifications: application.PermissionDeny,
		application.PermissionClipboardRead: application.PermissionDeny,
	}
}

func (s *Shell) window(url string, width, height int) application.WebviewWindowOptions {
	return application.WebviewWindowOptions{
		Title:                      s.cfg.Title,
		Width:                      width,
		Height:                     height,
		MinWidth:                   s.cfg.MinWidth,
		MinHeight:                  s.cfg.MinHeight,
		URL:                        url,
		Frameless:                  true,
		BackgroundColour:           application.NewRGB(250, 250, 251),
		DevToolsEnabled:            false,
		DefaultContextMenuDisabled: true,
		Permissions:                windowPermissions(),
		Windows: application.WindowsWindow{
			// Lets CSS app-region drag and caption hit testing work in the
			// frameless window, together with the native drag fallback below.
			NonClientRegionSupport: true,
		},
	}
}

// Run blocks on the native message loop until the application exits.
func (s *Shell) Run() error { return s.app.Run() }

// Stop cancels the in-process host and destroys both windows. It is safe to
// call more than once and from any goroutine.
func (s *Shell) Stop() {
	s.quit.Do(func() {
		s.mu.Lock()
		callback := s.cfg.OnMainClose
		s.mu.Unlock()
		if callback != nil {
			callback()
		}
		// Quit itself is a no-op before Run installs the platform application.
		application.InvokeAsync(s.app.Quit)
	})
}

// Shutdown stops the shell when the in-process host ends on its own.
func (s *Shell) Shutdown() { s.Stop() }

func (s *Shell) mainWindow() *application.WebviewWindow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.main
}

func (s *Shell) settingsWindow() *application.WebviewWindow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.panel
}

func toggle(w *application.WebviewWindow) error {
	if w == nil {
		return ErrInvalid
	}
	if w.IsMaximised() {
		w.UnMaximise()
		return nil
	}
	w.Maximise()
	return nil
}

// drag moves a frameless window with the cursor after a titlebar mousedown
// that the web content could not resolve as a native drag region.
func drag(w *application.WebviewWindow) error {
	if w == nil {
		return ErrInvalid
	}
	hwnd := w.NativeWindow()
	if hwnd == nil {
		return ErrInvalid
	}
	application.InvokeSync(func() {
		w32.ReleaseCapture()
		w32.SendMessage(w32.HWND(uintptr(hwnd)), w32.WM_NCLBUTTONDOWN, w32.HTCAPTION, 0)
	})
	return nil
}

// CloseMain enters the same confirmation path as a native close gesture.
func (s *Shell) CloseMain() error {
	w := s.mainWindow()
	if w == nil {
		return ErrInvalid
	}
	s.requestQuit(w)
	return nil
}

// MinimiseMain minimises the main window.
func (s *Shell) MinimiseMain() error {
	w := s.mainWindow()
	if w == nil {
		return ErrInvalid
	}
	w.Minimise()
	return nil
}

// MaximiseMain toggles the main window between maximised and restored.
func (s *Shell) MaximiseMain() error { return toggle(s.mainWindow()) }

// DragMain starts a native titlebar drag for the main window.
func (s *Shell) DragMain() error { return drag(s.mainWindow()) }

// PickDirectory shows the native folder picker over the main window and
// returns the folder the user chose. Only an explicit user gesture may call
// it: nothing in the host opens the dialog on its own. Cancelling returns an
// empty path and no error, and a file can never be picked.
func (s *Shell) PickDirectory() (string, error) {
	// One native dialog at a time: a second request must not stack another
	// modal window on the message loop.
	if !s.picker.TryLock() {
		return "", ErrPickerBusy
	}
	defer s.picker.Unlock()
	s.mu.Lock()
	main, closing := s.main, s.closing
	s.mu.Unlock()
	// Without a main window there is nothing to attach the modal dialog to.
	if main == nil || closing {
		return "", ErrInvalid
	}
	// PromptForSingleSelection shows the dialog on the UI thread and waits for
	// it there; the request itself arrives on its own goroutine, so the message
	// loop keeps pumping the dialog until the user answers it.
	path, err := s.app.Dialog.OpenFile().
		SetTitle("选择工作区文件夹").
		CanChooseFiles(false).
		CanChooseDirectories(true).
		CanCreateDirectories(true).
		AttachToWindow(main).
		PromptForSingleSelection()
	if err != nil {
		if pickerCancelled(err) {
			return "", nil
		}
		return "", errors.New("无法打开文件夹选择框")
	}
	if path == "" {
		return "", nil
	}
	// The folder dialog cannot return a file, but the contract is checked
	// rather than trusted.
	if info, statErr := os.Stat(path); statErr != nil || !info.IsDir() {
		return "", errors.New("所选路径不是文件夹")
	}
	return path, nil
}

// pickerCancelled reports whether the dialog reported its own cancellation.
// Wails reports it as an unexported sentinel (cfd.ErrorCancelled, "cancelled by
// user"); a module outside Wails can only match that message.
func pickerCancelled(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "cancelled by user")
}

// OpenSettings focuses the single settings window, creating it on first use,
// and asks the open page to switch sections without a reload.
func (s *Shell) OpenSettings(section string) error {
	page, err := Section(section)
	if err != nil {
		return err
	}
	// There is exactly one settings window: concurrent requests serialise here
	// so a double click can never create a second one.
	s.panelLock.Lock()
	defer s.panelLock.Unlock()
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return ErrInvalid
	}
	launch, panel := s.launch, s.panel
	s.mu.Unlock()
	if launch == "" {
		return ErrInvalid
	}
	if panel == nil {
		_, settingsURL, err := Entry(launch, page)
		if err != nil {
			return err
		}
		opts := s.window(settingsURL, s.cfg.Width*3/4, s.cfg.Height*3/4)
		opts.Name, opts.Title = settingsWindowName, "QuailHarness 设置"
		application.InvokeSync(func() { panel = s.app.Window.NewWithOptions(opts) })
		s.mu.Lock()
		s.panel = panel
		s.mu.Unlock()
		return nil
	}
	panel.Restore()
	panel.Show()
	panel.Focus()
	// Already open: switch pages in place, without reloading the window.
	panel.ExecJS(sectionScript(page))
	return nil
}

// sectionScript switches the open settings page without navigating.
func sectionScript(page string) string {
	return "window.dispatchEvent(new CustomEvent(" + quote(sectionEvent) + ",{detail:" + quote(page) + "}))"
}

func quote(v string) string {
	out := make([]rune, 0, len(v)+2)
	out = append(out, '"')
	for _, r := range v {
		switch r {
		case '"', '\\':
			out = append(out, '\\', r)
		default:
			if r < 0x20 || r == 0x7f {
				continue
			}
			out = append(out, r)
		}
	}
	return string(append(out, '"'))
}

// CloseSettings hides the settings window; the process keeps running.
func (s *Shell) CloseSettings() error {
	w := s.settingsWindow()
	if w == nil {
		return ErrInvalid
	}
	hideSettings(w)
	return nil
}

// hideSettings closes the settings window for the user and asks the open page
// to drop anything secret from its DOM at once. The script is a fixed literal,
// so no value from the host ever reaches it. It is dispatched before the hide:
// a hidden WebView2 may throttle script execution.
func hideSettings(w *application.WebviewWindow) {
	if w == nil {
		return
	}
	w.ExecJS(settingsHideScript)
	w.Hide()
}

// MinimiseSettings minimises the settings window.
func (s *Shell) MinimiseSettings() error {
	w := s.settingsWindow()
	if w == nil {
		return ErrInvalid
	}
	w.Minimise()
	return nil
}

// MaximiseSettings toggles the settings window between maximised and restored.
func (s *Shell) MaximiseSettings() error { return toggle(s.settingsWindow()) }

// DragSettings starts a native titlebar drag for the settings window.
func (s *Shell) DragSettings() error { return drag(s.settingsWindow()) }
