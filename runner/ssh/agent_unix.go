//go:build !windows

package ssh

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
)

func openLocalAgent(ctx context.Context) (io.ReadWriteCloser, error) {
	path := os.Getenv("SSH_AUTH_SOCK")
	if !filepath.IsAbs(path) {
		return nil, os.ErrNotExist
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}

func forkedSSHParent(parent, expected uint32) bool { return false }
