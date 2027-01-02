//go:build unix

package workbench

import "os"

func protect(dir string) error { return os.Chmod(dir, 0700) }
