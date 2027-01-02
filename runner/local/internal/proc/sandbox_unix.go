//go:build (linux && !android) || (darwin && !ios)

package proc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/superquail/quailharness/runner/local/internal/workspacelock"
)

func sandbox(s Spec, prefixFor func(string, string) []string) (Spec, error) {
	if !filepath.IsAbs(s.Root) {
		return s, errors.New("sandbox requires an absolute workspace")
	}
	root, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		return s, err
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() || root == "/" {
		return s, errors.New("invalid sandbox workspace")
	}
	if s.Dir == "" {
		s.Dir = root
	}
	dir, err := filepath.EvalSymlinks(s.Dir)
	if err != nil {
		return s, err
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return s, errors.New("sandbox working directory outside workspace")
	}
	s.Dir = dir
	for _, grant := range s.Trusted {
		if !filepath.IsAbs(grant.Path) || grant.Path == "/" || grant.Identity == "" {
			return s, os.ErrPermission
		}
		real, err := filepath.EvalSymlinks(grant.Path)
		if err != nil || real != grant.Path {
			return s, os.ErrPermission
		}
		id, err := workspacelock.Identity(real)
		if err != nil || id != grant.Identity {
			return s, os.ErrPermission
		}
	}
	prefix := prefixFor(root, dir)
	// Check the actual policy and namespace setup before accepting a job.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, prefix[0], append(prefix[1:], "/usr/bin/true")...)
	probe.Dir = dir
	if err := probe.Run(); err != nil {
		return s, fmt.Errorf("sandbox unavailable (%s): %w", prefix[0], err)
	}
	s.Argv = append(prefix, s.Argv...)
	return s, nil
}
