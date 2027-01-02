package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

func newDirectory() entry {
	if runtime.GOOS == "windows" {
		return entry{directory, 0777}
	}
	return entry{directory, 0700}
}

type workspace struct {
	*Store
	opts          Options
	verifyOnly    bool
	root, objects *os.Root
	lock          *os.File
	journal       string
	excluded      []string
}

func (w *workspace) close() { w.lock.Close(); w.root.Close(); w.objects.Close() }
func nested(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}
func (s *Store) workspace(ctx context.Context, name string, opts Options) (*workspace, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	abs, err := canonical(name)
	if err != nil {
		return nil, err
	}
	if nested(s.dir, abs) {
		return nil, errors.New("workspace inside checkpoint store")
	}
	if opts.AutoLimit < 0 || opts.AutoLimit > MaxFileBytes {
		return nil, errors.New("invalid checkpoint file limit")
	}
	w := &workspace{Store: s, opts: opts}
	skips := append([]string{}, opts.Exclude...)
	if nested(abs, s.dir) {
		skips = append(skips, s.dir)
	}
	for _, skip := range skips {
		if filepath.IsAbs(skip) {
			if !nested(abs, skip) {
				continue
			}
			skip, err = filepath.Rel(abs, skip)
			if err != nil {
				return nil, err
			}
		}
		p := filepath.ToSlash(filepath.Clean(skip))
		if !validPath(p) {
			return nil, fmt.Errorf("invalid exclusion %q", skip)
		}
		w.excluded = append(w.excluded, strings.ToLower(p))
	}
	key := abs
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		key = strings.ToLower(key)
	}
	id := digest([]byte(key))
	w.journal = "pending-" + id
	w.objects, err = os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			w.objects.Close()
			if w.lock != nil {
				w.lock.Close()
			}
		}
	}()
	w.lock, err = w.objects.OpenFile("lock-"+id, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	for {
		var ok bool
		ok, err = tryLock(w.lock)
		if err != nil {
			return nil, err
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			err = ctx.Err()
			return nil, err
		case <-time.After(15 * time.Millisecond):
		}
	}
	w.root, err = os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	return w, nil
}
func (w *workspace) skip(p string) bool {
	if reserved(p) {
		return true
	}
	p = strings.ToLower(p)
	for _, prefix := range w.excluded {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}

// Only read errors on a workspace file may signal a transient omission.
// Object-store errors, directory errors and access denials remain fatal.
func (w *workspace) readFailure(err error) (string, error) {
	if w.opts.AutoLimit > 0 && fileLocked(err) {
		return locked, nil
	}
	return "", err
}

func (w *workspace) inspect(p string, persist bool) (entry, error) {
	var e entry
	// Lstat every component, including paths absent from the filtered snapshot.
	for i := 0; i <= len(p); i++ {
		if i < len(p) && p[i] != '/' {
			continue
		}
		info, err := w.root.Lstat(p[:i])
		if errors.Is(err, fs.ErrNotExist) {
			return entry{}, nil
		}
		if err != nil {
			if persist && i == len(p) {
				e.Hash, err = w.readFailure(err)
			}
			return e, err
		}
		if i < len(p) {
			if !info.IsDir() {
				return e, fmt.Errorf("unsafe parent %s", p[:i])
			}
			continue
		}
		e.Mode = uint32(info.Mode().Perm())
		if info.IsDir() {
			e.Hash = directory
			return e, nil
		}
		if !info.Mode().IsRegular() {
			return e, fmt.Errorf("unsafe file %s", p)
		}
		if persist && w.opts.AutoLimit > 0 && info.Size() > w.opts.AutoLimit {
			return entry{Hash: oversized}, nil
		}
		if persist && w.opts.Cache != nil {
			e.Hash, err = w.cachedFile(p, info)
			return e, err
		}
		data, err := regular(w.root, p)
		if err != nil {
			if persist {
				e.Hash, err = w.readFailure(err)
			}
			return e, err
		}
		if !persist || w.verifyOnly {
			e.Hash = digest(data)
			return e, nil
		}
		e.Hash, err = putObject(w.objects, "blob-", data)
		return e, err
	}
	return e, fs.ErrInvalid
}
func (w *workspace) scan(ctx context.Context) (tree, error) {
	if len(w.opts.Targets) > 0 {
		return w.scanTargets(ctx)
	}
	t := tree{}
	var mu sync.Mutex
	record := func(p string, e entry) {
		mu.Lock()
		if e.partial() {
			e.Mode = 0
			if w.opts.Skipped != nil {
				w.opts.Skipped[p] = true
			}
		}
		t[p] = e
		mu.Unlock()
	}
	inspect := func(p string, regular bool) error {
		e, err := w.inspect(p, true)
		if err != nil {
			return err
		}
		if e.Hash == "" {
			return fmt.Errorf("file disappeared: %s", p)
		}
		if e.partial() && !regular {
			return fmt.Errorf("cannot skip directory or special file: %s", p)
		}
		record(p, e)
		return nil
	}
	// Only full automatic observations overlap file I/O. Manual captures,
	// target-limited tools, restore verification, and directories stay serial.
	var files chan string
	var workers sync.WaitGroup
	var cancel context.CancelCauseFunc
	parent := ctx
	if c := w.opts.Cache; c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.begin()
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		files = make(chan string)
		for range 4 {
			workers.Go(func() {
				for p := range files {
					if ctx.Err() != nil {
						return
					}
					if err := inspect(p, true); err != nil {
						cancel(err)
						return
					}
				}
			})
		}
	}
	err := fs.WalkDir(w.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if w.skip(p) || d.Type()&fs.ModeSymlink != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !validPath(p) {
			return fmt.Errorf("unsafe path %q", p)
		}
		if w.opts.Ignored[p] {
			record(p, entry{Hash: ignored})
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if files != nil && d.Type().IsRegular() {
			select {
			case files <- p:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return inspect(p, d.Type().IsRegular())
	})
	if c := w.opts.Cache; c != nil {
		if err != nil {
			cancel(err)
		}
		close(files)
		workers.Wait()
		err = context.Cause(ctx)
		if parent.Err() != nil {
			err = parent.Err()
		}
		c.end(err)
	}
	return t, err
}

func (w *workspace) scanTargets(ctx context.Context) (tree, error) {
	t := tree{}
	for _, target := range w.opts.Targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !validPath(target) {
			return nil, fmt.Errorf("invalid checkpoint target %q", target)
		}
		if w.skip(target) {
			continue
		}
		p := target
		for q := target; q != "."; q = path.Dir(q) {
			if w.opts.Ignored[q] {
				p = q
			}
		}
		if w.opts.Ignored[p] {
			t[p] = entry{Hash: ignored}
		} else {
			e, err := w.inspect(p, true)
			if err != nil {
				return nil, err
			}
			if e.Hash != "" {
				t[p] = e
			}
		}
		for parent := path.Dir(p); parent != "."; parent = path.Dir(parent) {
			if _, ok := t[parent]; ok {
				break
			}
			info, err := w.root.Lstat(parent)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				return nil, fmt.Errorf("unsafe parent %s", parent)
			}
			t[parent] = entry{directory, uint32(info.Mode().Perm())}
		}
	}
	return t, nil
}

// VerifyID computes the same identity as Capture without publishing blobs or
// a manifest. A previous policy may cover more files than the current one.
func (s *Store) VerifyID(ctx context.Context, name string, opts Options) (string, error) {
	opts.Cache = nil
	w, err := s.workspace(ctx, name, opts)
	if err != nil {
		return "", err
	}
	defer w.close()
	w.verifyOnly = true
	t, err := w.scan(ctx)
	if err != nil {
		return "", err
	}
	b, err := t.encode()
	if err != nil {
		return "", err
	}
	return digest(b), ctx.Err()
}

func (s *Store) capture(ctx context.Context, name string, opts Options) (Snapshot, error) {
	w, err := s.workspace(ctx, name, opts)
	if err != nil {
		return Snapshot{}, err
	}
	defer w.close()
	t, err := w.scan(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	return s.save(t)
}
func (s *Store) materialize(ctx context.Context, id, name string) error {
	t, err := s.load(id)
	if err != nil {
		return err
	}
	for p, e := range t {
		if e.partial() {
			return errors.New("cannot materialize an incomplete checkpoint")
		}
		if e.Hash == ignored {
			delete(t, p)
		}
	}
	w, err := s.workspace(ctx, name, Options{})
	if err != nil {
		return err
	}
	defer w.close()
	entries, err := fs.ReadDir(w.root.FS(), ".")
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return errors.New("materialization requires an empty directory")
	}
	_, err = w.commit(ctx, tree{}, t)
	return err
}
