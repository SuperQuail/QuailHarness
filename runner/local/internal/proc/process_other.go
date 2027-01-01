//go:build !windows && ((!linux && !darwin) || android || ios)

package proc

import "errors"

func Start(Spec) (Process, error) {
	return nil, errors.New("local process execution unsupported on this platform")
}
