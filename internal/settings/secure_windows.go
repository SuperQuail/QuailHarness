//go:build windows

package settings

import (
	"errors"
	"fmt"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// dpapiEntropy mixes application-specific bytes into the DPAPI protection so
// another program running as the same user cannot read the blob by calling
// CryptUnprotectData with the default entropy.
var dpapiEntropy = []byte("QuailHarness/settings/v1")

// dpapiBox stores credentials in a file only DPAPI can open, scoped to the
// current Windows user, so a copied data directory does not reveal them.
type dpapiBox struct {
	path string
}

func newSecretBox(dir string) secretBox {
	return &dpapiBox{path: filepath.Join(dir, secretsFile)}
}

// ephemeral reports false: DPAPI keeps the credentials across restarts for the
// same Windows user.
func (b *dpapiBox) ephemeral() bool { return false }

func (b *dpapiBox) load() (map[string]secretEntry, error) {
	blob, ok, err := readFileLimited(b.path, maxSecretFileSize)
	if err != nil || !ok {
		return map[string]secretEntry{}, err
	}
	plain, err := dpapiUnprotect(blob)
	if err != nil {
		return nil, err
	}
	defer zeroBytes(plain)
	return decodeSecrets(plain)
}

func (b *dpapiBox) save(entries map[string]secretEntry) error {
	plain, err := encodeSecrets(entries)
	if err != nil {
		return err
	}
	defer zeroBytes(plain)
	blob, err := dpapiProtect(plain)
	if err != nil {
		return err
	}
	// A file larger than the read limit would save successfully and then fail
	// to load, so refuse it here instead.
	if len(blob) > maxSecretFileSize {
		return fmt.Errorf("settings: credential store would exceed %d bytes", maxSecretFileSize)
	}
	return writeFileAtomic(b.path, blob)
}

func dpapiProtect(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("settings: there is nothing to protect")
	}
	entropy := windows.DataBlob{Size: uint32(len(dpapiEntropy)), Data: &dpapiEntropy[0]}
	in := windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("settings: protect credentials: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	protected := make([]byte, out.Size)
	copy(protected, unsafe.Slice(out.Data, int(out.Size)))
	return protected, nil
}

func dpapiUnprotect(blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("settings: stored credential file is empty")
	}
	entropy := windows.DataBlob{Size: uint32(len(dpapiEntropy)), Data: &dpapiEntropy[0]}
	in := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		// The error never carries the blob, so it is safe to wrap.
		return nil, fmt.Errorf("settings: stored credentials are not readable for this user: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	plain := make([]byte, out.Size)
	copy(plain, unsafe.Slice(out.Data, int(out.Size)))
	return plain, nil
}

// protectPath restricts a file or directory to the current user, so other
// accounts on the machine cannot read the settings or credential files.
func protectPath(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("settings: resolve current user: %w", err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return fmt.Errorf("settings: build security descriptor: %w", err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("settings: read security descriptor: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, acl, nil,
	); err != nil {
		return fmt.Errorf("settings: protect %s: %w", filepath.Base(path), err)
	}
	return nil
}

// replaceFile swaps a fully written file into place in one step, so a reader
// never sees a half written document.
func replaceFile(temp, dest string) error {
	from, err := windows.UTF16PtrFromString(temp)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dest)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return fmt.Errorf("settings: replace %s: %w", filepath.Base(dest), err)
	}
	return nil
}
