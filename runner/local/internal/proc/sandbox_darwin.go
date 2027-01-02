//go:build !ios

package proc

import "strconv"

func sandboxPrefix(root, dir string, trusted ...DirectoryAccess) []string {
	profile := `(version 1)
(allow default)
(deny file-read* file-write*)
(allow file-read* (subpath "/System") (subpath "/usr/bin") (subpath "/usr/lib") (subpath "/bin") (subpath "/dev") (literal "/") (literal "/private/etc/localtime"))
(allow file-read* file-write* (subpath (param "WORKSPACE")))
(allow file-write-data (literal "/dev/null"))`
	args := []string{"/usr/bin/sandbox-exec", "-D", "WORKSPACE=" + root}
	for i, g := range trusted {
		key := "GRANT" + strconv.Itoa(i)
		args = append(args, "-D", key+"="+g.Path)
		mode := "file-read*"
		if g.Write {
			mode += " file-write*"
		}
		profile += "\n(allow " + mode + " (subpath (param \"" + key + "\")))"
	}
	return append(args, "-p", profile)
}
