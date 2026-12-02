//go:build !linux

package landlock

import (
	"errors"
	"fmt"
	"os"
)

// ErrUnsupported is returned when the host OS does not support Linux Landlock.
var ErrUnsupported = errors.New("landlock is only supported on Linux")

// ABIVersion returns 0 on non-Linux hosts.
func ABIVersion() int {
	return 0
}

// Available returns false on non-Linux hosts.
func Available() bool {
	return false
}

// SupportsNetwork returns false on non-Linux hosts.
func SupportsNetwork() bool {
	return false
}

// Apply returns ErrUnsupported on non-Linux hosts.
func Apply(Policy) error {
	return ErrUnsupported
}

// Exec is unsupported on non-Linux hosts.
func Exec(string, []string) int {
	fmt.Fprintf(os.Stderr, "tillr-gate landlock-exec: %v\n", ErrUnsupported)
	return 2
}
