//go:build !windows

package native

import "testing"

func TestPickDirectoryUnsupported(t *testing.T) {
	s := &Shell{}
	path, err := s.PickDirectory()
	if path != "" || err != ErrUnsupportedPlatform {
		t.Fatalf("pick outside Windows = %q, %v", path, err)
	}
}
