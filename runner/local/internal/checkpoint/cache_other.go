//go:build !linux && !darwin && !windows

package checkpoint

import "os"

func changeTime(_ *os.File, _ os.FileInfo) int64 { return 0 }
