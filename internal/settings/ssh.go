package settings

import (
	"errors"
	"path/filepath"
)

// Keep the desktop opt-in out of Document. A normal settings save (including
// a browser save or a stale settings window) must never grant SSH access.
func (s *Store) DesktopSSH() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok, err := readFileLimited(filepath.Join(s.dir, "desktop-ssh"), 8)
	if err != nil || !ok {
		return false, err
	}
	switch string(raw) {
	case "enabled\n":
		return true, nil
	case "off\n":
		return false, nil
	}
	return false, errors.New("settings: invalid desktop SSH preference")
}
func (s *Store) SetDesktopSSH(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	text := "off\n"
	if enabled {
		text = "enabled\n"
	}
	return writeFileAtomic(filepath.Join(s.dir, "desktop-ssh"), []byte(text))
}
