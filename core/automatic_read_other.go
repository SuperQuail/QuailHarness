//go:build !unix && !windows

package core

import "os"

const supportsAutomaticRead = false

// Without reliable identity and link checks, do not serve automatic reads.
func ordinaryEntry(os.FileInfo) bool            { return false }
func ordinaryHandle(*os.File, os.FileInfo) bool { return false }
