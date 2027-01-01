//go:build !android

package proc

import "os"

// Construct a minimal view. Exposing a read-only host root would still
// allow arbitrary reads of the user's home and other checkouts.
func sandboxPrefix(root, dir string, trusted ...DirectoryAccess) []string {
	args := []string{"/usr/bin/bwrap", "--die-with-parent", "--unshare-pid", "--unshare-user", "--cap-drop", "ALL",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp"}
	for _, p := range []string{"/usr/bin", "/usr/lib", "/usr/lib64", "/lib", "/lib64", "/bin", "/etc/ld.so.cache", "/usr/share/locale", "/usr/share/zoneinfo"} {
		if _, err := os.Stat(p); err == nil {
			args = append(args, "--ro-bind", p, p)
		}
	}
	for _, g := range trusted {
		flag := "--ro-bind"
		if g.Write {
			flag = "--bind"
		}
		args = append(args, flag, g.Path, g.Path)
	}
	return append(args, "--bind", root, root, "--chdir", dir, "--setenv", "TMPDIR", "/tmp", "--")
}
