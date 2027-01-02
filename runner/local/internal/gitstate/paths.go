package gitstate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
)

const (
	// poolDir is the workspace pool, relative to the main worktree root. It
	// holds the isolated checkouts and is never part of anybody's baseline.
	poolDir = ".agents/worktrees"

	// maxPathBytes bounds one repository-relative path.
	maxPathBytes = 4096
)

// managed reports whether a path belongs to Git's own administration directory
// or to the workspace pool. Neither is ever reported as a change, inherited by
// a baseline or accepted as a filter.
func managed(rel string) bool {
	if rel == ".git" || strings.HasPrefix(rel, ".git/") {
		return true
	}
	return rel == poolDir || strings.HasPrefix(rel, poolDir+"/")
}

// checkRel refuses anything that is not a clean, forward-slash repository path:
// empty components, "." and ".." traversals, absolute or drive-qualified
// paths, backslashes (which would mean two different files on Windows),
// control characters and over-long input.
func checkRel(p string) error {
	switch {
	case p == "":
		return fmt.Errorf("%w: empty path", core.ErrDenied)
	case len(p) > maxPathBytes:
		return fmt.Errorf("%w: path longer than %d bytes", core.ErrDenied, maxPathBytes)
	case strings.HasPrefix(p, "/"):
		return fmt.Errorf("%w: %s is absolute", core.ErrDenied, clip(p))
	case strings.ContainsRune(p, '\\'):
		return fmt.Errorf("%w: %s contains a backslash", core.ErrDenied, clip(p))
	case hasDriveLetter(p):
		return fmt.Errorf("%w: %s is drive qualified", core.ErrDenied, clip(p))
	case strings.ContainsAny(p, "\x00\r\n"):
		return fmt.Errorf("%w: %s contains a control character", core.ErrDenied, clip(p))
	}
	for _, part := range strings.Split(p, "/") {
		switch part {
		case "", ".", "..":
			return fmt.Errorf("%w: %s is not a clean repository path", core.ErrDenied, clip(p))
		}
	}
	return nil
}

// joinPath resolves a checked repository path inside root. Every existing
// component above the final one must be a real directory: a link anywhere in
// the chain would let a capture read or a replay write outside the workspace.
func joinPath(root, rel string) (string, error) {
	if err := checkRel(rel); err != nil {
		return "", err
	}
	parts := strings.Split(rel, "/")
	current := root
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				// Nothing below a missing component exists either.
				break
			}
			return "", fmt.Errorf("gitstate: %s: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %s is reached through the link %s", core.ErrDenied, clip(rel), current)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%w: %s is behind the file %s", core.ErrDenied, clip(rel), current)
		}
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	separator := string(filepath.Separator)
	if !strings.HasPrefix(full, strings.TrimSuffix(root, separator)+separator) {
		return "", fmt.Errorf("%w: %s escapes %s", core.ErrDenied, clip(rel), root)
	}
	return full, nil
}

// allowedUntrackedPaths turns the caller's authorization list into validated
// repository paths. An empty list authorizes nothing by itself: it only means
// "no narrower selection".
func (r repo) allowedUntrackedPaths(list []string) ([]string, error) {
	if len(list) == 0 {
		return nil, nil
	}
	if len(list) > maxPathspecs {
		return nil, fmt.Errorf("%w: %d paths exceed the limit of %d", core.ErrLimit, len(list), maxPathspecs)
	}
	out := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, raw := range list {
		p, err := r.relPath(raw)
		if err != nil {
			return nil, err
		}
		if managed(p) {
			return nil, fmt.Errorf("%w: %s is a managed path", core.ErrDenied, p)
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

// authorized reports whether one untracked path was named by the caller,
// either exactly or as the contents of a listed directory.
func authorized(rel string, list []string) bool {
	for _, allow := range list {
		if rel == allow || strings.HasPrefix(rel, allow+"/") {
			return true
		}
	}
	return false
}

// secretNames are file names whose content is a credential. They are never
// inherited into a candidate workspace, whatever the caller authorizes: the
// whole point of an isolated copy is that it cannot leak a secret into another
// branch, another review or another model's context.
var secretNames = []string{
	".env", ".env.*",
	"*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.ppk", "*.kdbx",
	"id_rsa", "id_rsa.*", "id_dsa", "id_dsa.*", "id_ecdsa", "id_ecdsa.*",
	"id_ed25519", "id_ed25519.*",
	".npmrc", ".netrc", ".pypirc", ".htpasswd", ".git-credentials",
	"credentials", "credentials.json", "credentials.*",
	"service-account*.json", "*-credentials.json",
}

// publicEnvNames are the shared templates that look like a secret by name but
// carry no credential.
var publicEnvNames = map[string]bool{
	".env.example": true, ".env.sample": true, ".env.template": true, ".env.dist": true,
}

// cacheDirs are dependency, tool and build directories. They are excluded by
// default but may be inherited when the caller authorizes them explicitly.
var cacheDirs = []string{
	"node_modules", ".venv", "venv", "__pycache__", ".mypy_cache", ".pytest_cache",
	".cache", ".parcel-cache", ".next", ".nuxt", ".turbo", ".gradle", ".terraform",
	".tox", ".eggs", "target", "dist", "build", ".turbo-cache", ".svelte-kit",
}

// junkNames are operating-system leftovers that are never worth inheriting.
var junkNames = []string{".DS_Store", "Thumbs.db", "desktop.ini"}

// classifyUntracked decides whether one untracked path may be inherited. The
// second result names the rule that excluded it; an empty rule means the path
// is inherited. An explicit authorization overrides the cache and junk rules
// but never a secret.
func classifyUntracked(rel string, allowed bool) (bool, string) {
	if managed(rel) {
		return false, "managed"
	}
	name := path.Base(rel)
	if isSecret(name) {
		return false, "secret"
	}
	if !allowed {
		if isCache(rel) {
			return false, "cache"
		}
		if isJunk(name) {
			return false, "junk"
		}
	}
	return true, ""
}

func isSecret(name string) bool {
	if publicEnvNames[strings.ToLower(name)] {
		return false
	}
	for _, pattern := range secretNames {
		if ok, _ := path.Match(pattern, name); ok {
			return true
		}
	}
	return false
}

func isCache(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		for _, dir := range cacheDirs {
			if part == dir {
				return true
			}
		}
	}
	return false
}

func isJunk(name string) bool {
	for _, junk := range junkNames {
		if strings.EqualFold(name, junk) {
			return true
		}
	}
	return false
}
