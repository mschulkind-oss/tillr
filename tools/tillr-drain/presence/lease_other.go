//go:build !linux

package presence

import (
	"fmt"
	"runtime"
	"syscall"
)

func openForWritingLease(_ uintptr, path string) (StreamState, error) {
	return 0, fmt.Errorf("taking a read lease on %s: %w (F_SETLEASE is unsupported on %s)", path, syscall.ENOSYS, runtime.GOOS)
}
