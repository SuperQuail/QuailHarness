//go:build !windows

package native

import "errors"

// ErrUnsupportedPlatform reports that the native window shell is Windows-only.
// The rest of the repository must keep building without GUI libraries.
var ErrUnsupportedPlatform = errors.New("桌面窗口当前仅支持 Windows")

// Config mirrors the Windows shell options so command code compiles everywhere.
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

// Shell is the placeholder desktop shell on platforms without a native host.
type Shell struct{}

// New refuses to build a desktop shell outside Windows.
func New(Config) (*Shell, error) { return nil, ErrUnsupportedPlatform }

// Attach refuses to open a window outside Windows.
func (s *Shell) Attach(string) error { return ErrUnsupportedPlatform }

// Run refuses to start a message loop outside Windows.
func (s *Shell) Run() error { return ErrUnsupportedPlatform }

// PickDirectory refuses to open a folder picker outside Windows.
func (s *Shell) PickDirectory() (string, error) { return "", ErrUnsupportedPlatform }

// Stop stops nothing: there is no window to release.
func (s *Shell) Stop() {}

// Shutdown stops nothing: there is no window to release.
func (s *Shell) Shutdown() {}
