package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
)

// Owner is a process-lifetime lease. A crash releases the OS lock even if
// the file remains. IDs are never reused, including across concurrent opens.
type Owner struct {
	ID   string
	root *os.Root
	file *os.File
}

func NewOwner(root *os.Root) (*Owner, error) {
	if err := root.MkdirAll("owners", 0700); err != nil {
		return nil, err
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(b[:])
	f, err := root.OpenFile(filepath.Join("owners", id), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if err := tryLock(f); err != nil {
		f.Close()
		return nil, err
	}
	return &Owner{ID: id, root: root, file: f}, nil
}

// OwnerActive probes the existing lease with a shared, nonblocking lock. A
// cold probe never creates, writes, claims or removes another process's file.
func OwnerActive(dir, id string) (bool, error) {
	if len(id) != 32 {
		return false, os.ErrInvalid
	}
	if _, err := hex.DecodeString(id); err != nil {
		return false, os.ErrInvalid
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	path := filepath.Join("owners", id)
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || !singleLink(filepath.Join(dir, path), info) {
		return false, os.ErrPermission
	}
	f, err := root.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	err = lockFile(f, false)
	if errors.Is(err, ErrBusy) {
		return true, nil
	}
	return false, err
}

func (o *Owner) Alive(id string) (bool, error) {
	if _, err := hex.DecodeString(id); err != nil || len(id) != 32 {
		return false, os.ErrInvalid
	}
	path := filepath.Join("owners", id)
	f, err := o.root.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = tryLock(f)
	f.Close()
	if errors.Is(err, ErrBusy) {
		return true, nil
	}
	if err == nil {
		_ = o.root.Remove(path)
	}
	return false, err
}

func (o *Owner) Close() error {
	err := o.file.Close()
	_ = o.root.Remove(filepath.Join("owners", o.ID))
	return err
}
