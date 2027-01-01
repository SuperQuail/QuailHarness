//go:build !windows

package settings

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// memoryBox keeps credentials in this process only. Platforms other than
// Windows have no credential store wired into this package, and writing
// credentials as clear text would be worse than losing them on exit, so the
// map never reaches the disk.
type memoryBox struct {
	mu      sync.Mutex
	entries map[string]secretEntry
}

func newSecretBox(string) secretBox { return &memoryBox{} }

// ephemeral reports true: the credentials are gone once the process exits.
func (b *memoryBox) ephemeral() bool { return true }

func (b *memoryBox) load() (map[string]secretEntry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return cloneEntries(b.entries), nil
}

func (b *memoryBox) save(entries map[string]secretEntry) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = cloneEntries(entries)
	return nil
}

// protectPath is a no-op here; the files are created with owner-only modes.
func protectPath(string) error { return nil }

// replaceFile swaps a fully written file into place in one step, so a reader
// never sees a half written document.
func replaceFile(temp, dest string) error {
	dir, err := os.Open(filepath.Dir(dest))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := os.Rename(temp, dest); err != nil {
		return fmt.Errorf("settings: replace %s: %w", filepath.Base(dest), err)
	}
	// Not every platform can sync a directory handle; durability of the rename
	// still holds where it cannot.
	if err := dir.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) {
		return fmt.Errorf("settings: sync %s: %w", filepath.Base(filepath.Dir(dest)), err)
	}
	return nil
}
