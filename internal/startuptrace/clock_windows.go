//go:build windows

package startuptrace

import (
	"time"

	"golang.org/x/sys/windows"
)

// Include loader and Go initialization time in the Windows startup measurement.
// Read the creation time only once, then keep the monotonic clock for all marks.
func init() {
	if !Enabled() {
		return
	}
	var created, exit, kernel, user windows.Filetime
	if windows.GetProcessTimes(windows.CurrentProcess(), &created, &exit, &kernel, &user) == nil {
		origin := time.Unix(0, created.Nanoseconds())
		if origin.Before(process.start) {
			process.start = process.start.Add(origin.Sub(process.start))
		}
	}
}
