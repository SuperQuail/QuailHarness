package gitstate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/superquail/quailharness/core"
)

// IgnoredUntracked returns only the paths outside Git's index. Ask Git for
// directory prefixes when an entire subtree is untracked and ignored. Never
// apply patterns directly to tracked files or follow paths from Git.
func IgnoredUntracked(ctx context.Context, root string) (map[string]bool, error) {
	info, err := os.Lstat(filepath.Join(root, ".git"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, core.ErrDenied
	}
	h, err := newHandle()
	if err != nil {
		return nil, err
	}
	out, err := h.raw(ctx, root, maxListBytes, "-c", "core.excludesFile="+os.DevNull,
		"ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z", "--", ".")
	if err != nil {
		return nil, err
	}
	ignored := make(map[string]bool)
	for len(out) > 0 {
		p, tail, ok := bytes.Cut(out, []byte{0})
		if !ok {
			return nil, core.ErrInvalid
		}
		name := strings.TrimSuffix(string(p), "/")
		if err := checkRel(name); err != nil {
			return nil, err
		}
		ignored[name] = true
		out = tail
	}
	return ignored, nil
}
