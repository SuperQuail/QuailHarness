package local

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// searchPath is shared by direct invocations, script environments, interpreter
// resolution and the settings preview. It never adds the current directory.
type searchPath struct {
	excluded []string
	dirs     []string
}

func (s searchPath) inWorkspace(path string) bool {
	for _, root := range s.excluded {
		if checkpointInside(root, path) {
			return true
		}
	}
	return false
}

// Check both spellings. A trusted-looking junction can point into a checkout
// or a package manager's project-local node_modules/.bin directory.
func (s searchPath) allowedDirectory(dir string) bool {
	return validDirectoryName(dir) && localVolume(dir) && !s.inWorkspace(dir) &&
		!strings.Contains(strings.ToLower(filepath.ToSlash(dir))+"/", "/node_modules/")
}

func (s searchPath) directory(dir string) string {
	if !s.allowedDirectory(dir) {
		return ""
	}
	real, err := resolvedSearchPath(dir)
	if err != nil || !s.allowedDirectory(real) {
		return ""
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return ""
	}
	return real
}

func executableSearch(root string, cfg EnvironmentConfig, trusted []string) searchPath {
	s := searchPath{dirs: []string{}}
	for _, dir := range append(slices.Clone(cfg.ExcludedRoots), root) {
		if !filepath.IsAbs(dir) || slices.Contains(s.excluded, dir) {
			continue
		}
		s.excluded = append(s.excluded, dir)
		if localVolume(dir) {
			if real, err := resolvedSearchPath(dir); err == nil && real != dir {
				s.excluded = append(s.excluded, real)
			}
		}
	}
	seen := map[string]bool{}
	add := func(dirs ...string) {
		for _, dir := range dirs {
			real := s.directory(dir)
			if real == "" {
				continue
			}
			key := real
			if runtime.GOOS == "windows" {
				key = strings.ToLower(real)
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			s.dirs = append(s.dirs, real)
		}
	}
	if runtime.GOOS == "windows" {
		if system := os.Getenv("SystemRoot"); validDirectoryName(system) {
			bin := filepath.Join(system, "System32")
			add(bin, system, filepath.Join(bin, "WindowsPowerShell", "v1.0"))
		}
	} else {
		add("/usr/bin", "/bin")
	}
	add(trusted...)
	add(cfg.ExtraPath...)
	if cfg.AutoDiscover {
		for _, list := range hostPathLists() {
			add(filepath.SplitList(list)...)
		}
	}
	if runtime.GOOS == "windows" {
		if pf := os.Getenv("ProgramFiles"); validDirectoryName(pf) {
			for _, rel := range []string{"PowerShell/7", "Git/bin", "Go/bin", "nodejs"} {
				add(filepath.Join(pf, rel))
			}
		}
		if local := os.Getenv("LOCALAPPDATA"); cfg.AutoDiscover && validDirectoryName(local) {
			add(filepath.Join(local, "Programs", "Git", "bin"))
		}
	} else {
		add("/usr/local/bin", "/usr/local/go/bin", "/opt/homebrew/bin")
	}
	return s
}

func (r *Runner) search() searchPath {
	cfg := r.cfg.Environment
	if r.registry != nil && r.base != nil && r.base != r {
		// A preference view or managed checkout must preserve the base
		// runner's static exclusions as well as the current registration set.
		cfg.ExcludedRoots = slices.Concat(cfg.ExcludedRoots, r.base.cfg.Environment.ExcludedRoots, []string{r.base.cfg.Root})
	}
	return executableSearch(r.cfg.Root, cfg, r.cfg.TrustedPath)
}

// Reject a link into the working tree even when its parent was trusted.
func (s searchPath) executable(path string, explicit bool) bool {
	if !explicit && s.inWorkspace(path) {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode()&0111 == 0 {
		return false
	}
	if explicit {
		return true
	}
	real, err := resolvedSearchPath(path)
	return err == nil && !s.inWorkspace(real) && localVolume(real)
}

func (s searchPath) resolve(name, dir string) (string, error) {
	dirs := s.dirs
	explicit := filepath.IsAbs(name) || filepath.Base(name) != name
	if filepath.IsAbs(name) {
		dirs = []string{""}
	} else if explicit {
		if !filepath.IsLocal(name) || dir == "" {
			return "", core.ErrDenied
		}
		dirs = []string{dir}
	}
	suffixes := []string{""}
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		suffixes = []string{".exe", ".com", ".cmd", ".bat"}
	}
	for _, base := range dirs {
		for _, suffix := range suffixes {
			candidate := filepath.Join(base, name+suffix)
			if s.executable(candidate, explicit) {
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("%w %q", ErrExecutableNotFound, name)
}
