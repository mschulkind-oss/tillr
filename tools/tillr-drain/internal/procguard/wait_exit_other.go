//go:build !linux

package procguard

import (
	"context"
	"fmt"
	"runtime"

	"golang.org/x/sys/unix"
)

// WaitProcessExit is only supported on Linux (pidfd + eventfd).
func WaitProcessExit(ctx context.Context, pid int, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fmt.Errorf("waiting for process %d exit: %w (pidfd is unsupported on %s)", pid, unix.ENOSYS, runtime.GOOS)
}
