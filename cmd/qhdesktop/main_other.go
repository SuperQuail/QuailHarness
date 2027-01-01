//go:build !windows

// Command qhdesktop is the QuailHarness desktop entry. The native window shell
// is Windows-only, so every other platform reports it and keeps building
// without GUI libraries.
package main

import (
	"fmt"
	"os"

	"github.com/superquail/quailharness/internal/native"
)

func main() {
	fmt.Fprintln(os.Stderr, native.ErrUnsupportedPlatform.Error())
	os.Exit(1)
}
