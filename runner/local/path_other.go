//go:build !windows

package local

import (
	"os"
	"path/filepath"
)

func resolvedSearchPath(path string) (string, error) { return filepath.EvalSymlinks(path) }

func hostPathLists() []string { return []string{os.Getenv("PATH")} }
func localVolume(string) bool { return true }
