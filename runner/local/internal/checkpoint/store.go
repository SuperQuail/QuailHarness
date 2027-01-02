package checkpoint

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	directory = "dir"
	ignored   = "ignored"
	oversized = "oversized"
	locked    = "locked"
)

type entry struct {
	Hash string
	Mode uint32
}
type tree map[string]entry

func (e entry) partial() bool { return e.Hash == oversized || e.Hash == locked }
func (e entry) omitted() bool { return e.Hash == ignored || e.partial() }

func (e entry) valid() bool {
	if e.omitted() {
		return e.Mode == 0
	}
	return e.Mode <= 0777 && (e.Hash == directory || validID(e.Hash))
}

func (s *Store) Partial(id string) (bool, error) {
	t, err := s.load(id)
	if err != nil {
		return false, err
	}
	return t.partial(), nil
}

func (t tree) partial() bool {
	for _, e := range t {
		if e.partial() {
			return true
		}
	}
	return false
}

type manifest struct {
	Version int
	Files   tree
}

func digest(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
func validID(id string) bool {
	if len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}
func canonical(name string) (string, error) {
	if name == "" {
		return "", errors.New("empty directory path")
	}
	absolute, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("expected real directory: %s", name)
	}
	return filepath.EvalSymlinks(absolute)
}
func openStore(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("empty checkpoint store")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name, err := canonical(dir)
	if err != nil {
		return nil, err
	}
	return &Store{name}, nil
}
func validPath(p string) bool {
	if !fs.ValidPath(p) || p == "." || !filepath.IsLocal(p) || strings.ContainsAny(p, "\\:\x00") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	return true
}
func reserved(p string) bool {
	lower := strings.ToLower(p)
	if strings.Contains("/"+lower+"/", "/.agents/worktrees/") {
		return true
	}
	for _, part := range strings.Split(lower, "/") {
		switch part {
		case ".git", ".alma-snapshots", ".ssh", ".aws", ".azure", ".kube", ".gnupg", ".docker", ".npmrc", ".pypirc", ".netrc", ".git-credentials", "credentials", "credentials.json", "secrets.json", "id_rsa", "id_ed25519", ".cache", "node_modules", "__pycache__", ".pytest_cache", ".venv", ".gradle", ".next", "target", "dist", "build":
			return true
		}
		// An interrupted publication can leave a private staging link. Never
		// capture it as user content or remove it during recovery.
		if strings.HasPrefix(part, ".qh-stage-") {
			return true
		}
		if part == ".env" || strings.HasPrefix(part, ".env.") || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") || strings.HasSuffix(part, ".p12") || strings.HasSuffix(part, ".pfx") {
			return true
		}
	}
	return false
}
func (t tree) validate() error {
	if t == nil {
		return errors.New("missing tree")
	}
	seen := map[string]bool{}
	for p, e := range t {
		if !validPath(p) || reserved(p) || !e.valid() {
			return fmt.Errorf("invalid checkpoint entry %q", p)
		}
		if parent := path.Dir(p); parent != "." && t[parent].Hash != directory {
			return fmt.Errorf("invalid parent of %q", p)
		}
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			k := strings.ToLower(p)
			if seen[k] {
				return fmt.Errorf("ambiguous path %q", p)
			}
			seen[k] = true
		}
	}
	return nil
}

// Publish only complete, synced files. An interrupted write leaves the destination untouched.
func publish(r *os.Root, name string, data []byte, mode fs.FileMode, replace bool, check func() error) error {
	tmp := path.Join(path.Dir(name), ".qh-stage-"+rand.Text())
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer r.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	if replace {
		return r.Rename(tmp, name)
	}
	return r.Link(tmp, name)
}
func regular(r *os.Root, p string) ([]byte, error) {
	info, err := r.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", p)
	}
	if info.Size() < 0 || info.Size() > maxObjectBytes {
		return nil, fmt.Errorf("%s exceeds checkpoint limit of %d bytes", p, maxObjectBytes)
	}
	f, err := r.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, now) || !now.Mode().IsRegular() {
		return nil, fmt.Errorf("file changed during open: %s", p)
	}
	return readSize(f, p, info.Size())
}

func readSize(f *os.File, p string, size int64) ([]byte, error) {
	b := make([]byte, int(size)+1)
	n, err := io.ReadFull(f, b)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	if int64(n) != size {
		return nil, fmt.Errorf("file changed size during capture: %s", p)
	}
	return b[:n], nil
}

const maxObjectBytes = 64 << 20

const MaxFileBytes = maxObjectBytes

// Missing backing objects indicate corruption. A path outside the captured
// scope has no blob by design.
func objectError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("missing checkpoint object: %v", err)
	}
	return err
}
func (s *Store) get(prefix, id string) ([]byte, error) {
	if !validID(id) {
		return nil, errors.New("invalid checkpoint hash")
	}
	r, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b, err := regular(r, prefix+id)
	if err != nil {
		return nil, err
	}
	if digest(b) != id {
		return nil, fmt.Errorf("corrupt checkpoint object %s", id)
	}
	return b, nil
}
func (s *Store) put(prefix string, b []byte) (string, error) {
	r, err := os.OpenRoot(s.dir)
	if err != nil {
		return "", err
	}
	defer r.Close()
	return putObject(r, prefix, b)
}

// Automatic scans already hold a pinned object directory. Reuse it for every
// file, including when another capture wins publication of the same blob.
func putObject(r *os.Root, prefix string, b []byte) (string, error) {
	if len(b) > maxObjectBytes {
		return "", fmt.Errorf("checkpoint object exceeds %d bytes", maxObjectBytes)
	}
	id := digest(b)
	info, err := r.Lstat(prefix + id)
	if err == nil {
		if !info.Mode().IsRegular() || info.Size() != int64(len(b)) {
			return "", fmt.Errorf("invalid checkpoint object %s", id)
		}
		return id, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	err = publish(r, prefix+id, b, 0600, false, nil)
	if errors.Is(err, os.ErrExist) {
		var stored []byte
		stored, err = regular(r, prefix+id)
		if err == nil && digest(stored) != id {
			return "", fmt.Errorf("corrupt checkpoint object %s", id)
		}
	}
	return id, err
}
func (t tree) encode() ([]byte, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	return json.Marshal(manifest{1, t})
}
func (s *Store) save(t tree) (Snapshot, error) {
	b, err := t.encode()
	if err != nil {
		return Snapshot{}, err
	}
	id, err := s.put("tree-", b)
	return Snapshot{id}, err
}
func (s *Store) load(id string) (tree, error) {
	b, err := s.get("tree-", id)
	if err != nil {
		return nil, err
	}
	var m manifest
	if err = json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m.Version != 1 {
		return nil, errors.New("unsupported checkpoint version")
	}
	return m.Files, m.Files.validate()
}
func (s *Store) read(ctx context.Context, id, p string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validPath(p) {
		return nil, fs.ErrInvalid
	}
	t, err := s.load(id)
	if err != nil {
		return nil, objectError(err)
	}
	e, ok := t[p]
	if !ok || e.omitted() {
		return nil, fs.ErrNotExist
	}
	if e.Hash == directory {
		return nil, fmt.Errorf("%s is a directory", p)
	}
	b, err := s.get("blob-", e.Hash)
	return b, objectError(err)
}
