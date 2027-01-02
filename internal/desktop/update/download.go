package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// QuailEgg writes sha256sum text. Never accept a prefix match, path alias,
// or ambiguous second entry for the executable.
func checksum(data []byte) (string, error) {
	var sum string
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != installerName {
			continue
		}
		if _, err := hex.DecodeString(fields[0]); err != nil || len(fields[0]) != sha256.Size*2 || sum != "" {
			return "", errRelease
		}
		sum = strings.ToLower(fields[0])
	}
	if sum == "" {
		return "", errRelease
	}
	return sum, nil
}

func (u *Updater) fetch(ctx context.Context, dir string, a asset, progress func(int)) error {
	res, err := u.get(ctx, a.URL)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.ContentLength >= 0 && res.ContentLength != a.Size {
		return errRelease
	}
	file, err := os.OpenFile(filepath.Join(dir, a.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	// The release metadata supplies the size even for a chunked CDN response.
	reader := io.LimitReader(res.Body, a.Size+1)
	buf := make([]byte, 64*1024)
	var written int64
	last := 0
	for {
		n, readErr := reader.Read(buf)
		written += int64(n)
		if written > a.Size {
			return errRelease
		}
		if _, err := file.Write(buf[:n]); err != nil {
			return err
		}
		if p := int(100 * written / a.Size); progress != nil && p > last && p < 100 {
			progress(p)
			last = p
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if written != a.Size {
		return io.ErrUnexpectedEOF
	}
	return file.Close()
}

func verify(path, expected string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != expected {
		return errRelease
	}
	return nil
}

func (u *Updater) download(ctx context.Context, r release) error {
	progress := func(p int) { u.notify(Status{Phase: "downloading", Version: r.tag, Percent: p}) }
	progress(0)
	dir, err := os.MkdirTemp("", "QuailHarness-update-")
	if err != nil {
		return err
	}
	handedOff := false
	defer func() {
		if !handedOff {
			os.RemoveAll(dir)
		}
	}()
	if err := u.fetch(ctx, dir, r.checksums, nil); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, checksumsName))
	if err != nil {
		return err
	}
	sum, err := checksum(data)
	if err != nil {
		return err
	}
	if err := u.fetch(ctx, dir, r.installer, progress); err != nil {
		return err
	}
	progress(100)
	path := filepath.Join(dir, installerName)
	if err := verify(path, sum); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	u.notify(Status{Phase: "installing", Version: r.tag, Percent: 100})
	if err := u.install(ctx, path, sum); err != nil {
		return err
	}
	handedOff = true
	return nil
}
