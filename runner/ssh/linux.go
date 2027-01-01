//go:build linux

package ssh

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
	"golang.org/x/sys/unix"
)

func private(dir string) error {
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return core.ErrDenied
	}
	return nil
}
func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", core.ErrDenied
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".qh-runner")
	return dir, private(dir)
}

var ErrSocketProc = errors.New("long Unix socket path requires access to /proc/self/fd")

// Keep the directory pinned until ListenUnix has unlinked the socket on Close.
func controlSocket(dir string) (string, func(), error) {
	const name = "control.sock"
	path := filepath.Join(dir, name)
	if len(path) < len(unix.RawSockaddrUnix{}.Path) {
		return path, func() {}, nil
	}
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", nil, err
	}
	release := func() { unix.Close(fd) }
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&0077 != 0 || int(st.Uid) != os.Geteuid() {
		release()
		return "", nil, core.ErrDenied
	}
	short := "/proc/self/fd/" + strconv.Itoa(fd)
	var target unix.Stat_t
	if unix.Stat(short, &target) != nil || target.Dev != st.Dev || target.Ino != st.Ino {
		release()
		return "", nil, ErrSocketProc
	}
	return filepath.Join(short, name), release, nil
}

func peer(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = raw.Control(func(fd uintptr) {
		u, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if e != nil || int(u.Uid) != os.Geteuid() {
			return
		}
		// A read-only bind of / can still expose a Unix socket. Reject peers
		// inside the separate user namespace used by the workspace sandbox.
		here, e := os.Stat("/proc/self/ns/user")
		if e != nil {
			return
		}
		there, e := os.Stat("/proc/" + strconv.Itoa(int(u.Pid)) + "/ns/user")
		ok = e == nil && os.SameFile(here, there)
	})
	return err == nil && ok
}

// Bridge is the only SSH-facing command. It never starts a service.
func Bridge(in io.Reader, out io.Writer) error {
	dir, err := homeDir()
	if err != nil {
		return err
	}
	socket, release, err := controlSocket(dir)
	if err != nil {
		return err
	}
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
	release()
	if err != nil {
		return err
	}
	if !peer(c) {
		c.Close()
		return core.ErrDenied
	}
	return bridge(c, in, out)
}
func inode(path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return "", core.ErrDenied
	}
	stat := st.Sys().(*syscall.Stat_t)
	// Birth time distinguishes a recreated directory even if the filesystem
	// immediately recycles its inode. Older filesystems may lack STATX_BTIME.
	var x unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_INO|unix.STATX_BTIME, &x); err == nil && x.Mask&unix.STATX_BTIME != 0 {
		if x.Ino != stat.Ino {
			return "", core.ErrConflict
		}
		return key([]any{uint64(stat.Dev), stat.Ino, x.Btime.Sec, x.Btime.Nsec}), nil
	}
	return key([]uint64{uint64(stat.Dev), stat.Ino}), nil
}
func repository(root string) string {
	dir := filepath.Join(root, ".git")
	fi, err := os.Lstat(dir)
	if err != nil {
		return ""
	}
	if fi.Mode().IsRegular() && fi.Size() < 4096 {
		b, e := os.ReadFile(dir)
		if e != nil || !strings.HasPrefix(string(b), "gitdir: ") {
			return ""
		}
		dir = strings.TrimSpace(string(b[8:]))
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
	}
	if f, e := os.Lstat(filepath.Join(dir, "HEAD")); e != nil || !f.Mode().IsRegular() {
		return ""
	}
	common := filepath.Join(dir, "commondir")
	if fi, e := os.Lstat(common); e == nil {
		if !fi.Mode().IsRegular() || fi.Size() > 4096 {
			return ""
		}
		b, e := os.ReadFile(common)
		if e != nil {
			return ""
		}
		target := strings.TrimRight(string(b), "\r\n")
		if target == "" {
			return ""
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		dir = target
	} else if !os.IsNotExist(e) {
		return ""
	}
	if f, e := os.Stat(filepath.Join(dir, "objects")); e != nil || !f.IsDir() {
		return ""
	}
	id, _ := inode(dir)
	return id
}
func node(dir string) (string, error) {
	name := filepath.Join(dir, "node")
	b, err := os.ReadFile(name)
	if os.IsNotExist(err) {
		b = []byte(rand.Text())
		err = os.WriteFile(name, b, 0600)
	}
	if err != nil || len(b) < 16 {
		return "", core.ErrDenied
	}
	return key([]any{string(b), os.Geteuid()}), nil
}

// Serve pins the complete allowlist before accepting any connections.
func Serve(ctx context.Context, paths ...string) error {
	if len(paths) == 0 {
		return core.ErrInvalid
	}
	dir, err := homeDir()
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return core.ErrBusy
	}
	nodeID, err := node(dir)
	if err != nil {
		return err
	}
	roots := make(map[string]*service)
	generation := rand.Text()
	for _, root := range paths {
		if !valid(Config{Host: "local", Root: root}) || roots[root] != nil {
			return core.ErrInvalid
		}
		real, e := filepath.EvalSymlinks(root)
		if e != nil || real != root || strings.HasPrefix(root+"/", dir+"/") || strings.HasPrefix(dir+"/", root+"/") {
			return core.ErrDenied
		}
		fileID, err := inode(root)
		if err != nil {
			return err
		}
		identity := key([]string{nodeID, root, fileID})
		repo := repository(root)
		state := filepath.Join(dir, identity)
		if err = private(state); err != nil {
			return err
		}
		j := &journal{dir: filepath.Join(state, "receipts")}
		if err = private(j.dir); err != nil {
			return err
		}
		if err = j.scan(); err != nil {
			return err
		}
		r, err := local.New(local.Config{Root: root, StateDir: state})
		if err != nil {
			return err
		}
		defer r.Close()
		verify := func() bool {
			p, e := r.WorkspaceRoot(ctx, core.WorkspaceRef{})
			id, _ := inode(root)
			return e == nil && p == root && id == fileID && repository(root) == repo
		}
		s := newService(ctx, r, root, identity, repo, j, verify)
		s.meta.Generation = generation
		if info, err := os.Stat("/usr/bin/bwrap"); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			s.meta.Capabilities = append(s.meta.Capabilities, "sandbox")
		}
		roots[root] = s
	}
	socket, release, err := controlSocket(dir)
	if err != nil {
		return err
	}
	defer release()
	if f, e := os.Lstat(socket); e == nil {
		if f.Mode()&os.ModeSocket == 0 {
			return core.ErrDenied
		}
		if err = os.Remove(socket); err != nil {
			return err
		}
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer ln.Close()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	var connections sync.WaitGroup
	slots := make(chan struct{}, 32)
	for {
		c, e := ln.AcceptUnix()
		if e != nil {
			if ctx.Err() != nil {
				break
			}
			if errors.Is(e, syscall.EINTR) {
				continue
			}
			return e
		}
		if !peer(c) {
			c.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
			connections.Go(func() { defer func() { <-slots }(); serve(ctx, roots, c) })
		default:
			c.Close()
		}
	}
	connections.Wait()
	for _, s := range roots {
		err = errors.Join(err, s.runner.Close())
		s.workers.Wait()
	}
	return err
}
