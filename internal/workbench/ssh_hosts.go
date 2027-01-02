package workbench

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/sshtarget"
)

// Read only literal aliases. Never expand Include, Match or patterns.
func (h *host) sshHosts() (object, error) {
	if !h.sshEnabled() {
		return nil, core.ErrDenied
	}
	empty := object{"hosts": []string{}}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || strings.HasPrefix(filepath.ToSlash(home), "//") {
		return nil, core.ErrDenied
	}
	root, err := os.OpenRoot(home)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return nil, core.ErrDenied
	}
	defer root.Close()
	folder, err := root.Lstat(".ssh")
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil || !folder.IsDir() {
		return nil, core.ErrDenied
	}
	ssh, err := root.OpenRoot(".ssh")
	if err != nil {
		return nil, core.ErrDenied
	}
	defer ssh.Close()
	pinned, err := ssh.Stat(".")
	if err != nil || !os.SameFile(folder, pinned) {
		return nil, core.ErrDenied
	}
	const limit = 1 << 20
	info, err := ssh.Lstat("config")
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, core.ErrDenied
	}
	file, err := ssh.Open("config")
	if err != nil {
		return nil, core.ErrDenied
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return nil, core.ErrDenied
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return nil, core.ErrDenied
	}
	return object{"hosts": sshAliases(string(data))}, nil
}

func sshAliases(config string) []string {
	hosts := []string{}
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(config, "\n") {
		line = strings.Trim(line, " \t\r")
		i := strings.IndexAny(line, " \t=")
		if i != len("Host") || !strings.EqualFold(line[:i], "Host") {
			continue
		}
		args := strings.TrimPrefix(strings.TrimLeft(line[i:], " \t"), "=")
		for {
			args = strings.TrimLeft(args, " \t")
			if args == "" || args[0] == '#' {
				break
			}
			var alias string
			if args[0] == '"' || args[0] == '\'' {
				var ok bool
				alias, args, ok = strings.Cut(args[1:], args[:1])
				if !ok || args != "" && args[0] != ' ' && args[0] != '\t' {
					break
				}
			} else if i := strings.IndexAny(args, " \t"); i >= 0 {
				alias, args = args[:i], args[i:]
			} else {
				alias, args = args, ""
			}
			// Do not reinterpret words inside compound or escaped patterns as aliases.
			if strings.ContainsAny(alias, `"'\`) {
				break
			}
			if !sshtarget.Alias(alias) {
				continue
			}
			key := strings.ToLower(alias)
			if !seen[key] {
				seen[key] = true
				hosts = append(hosts, alias)
			}
		}
	}
	return hosts
}
