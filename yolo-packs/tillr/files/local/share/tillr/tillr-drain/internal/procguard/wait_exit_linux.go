//go:build linux

package procguard

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// WaitProcessExit blocks until the process identified by (pid, start) exits, or until
// ctx is canceled. It waits on the kernel's pidfd exit notification rather than polling
// on elapsed time.
func WaitProcessExit(ctx context.Context, pid int, start string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("opening pidfd for process %d: %w", pid, err)
	}
	defer unix.Close(fd)

	// Recheck start time after opening pidfd so a PID reused before PidfdOpen is
	// never waited on as the original run face.
	currentStart, err := ProcessStart(pid)
	if ProcessGone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("verifying process %d: %w", pid, err)
	}
	if currentStart == "" || currentStart != start {
		return nil
	}

	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	if ctx.Done() != nil {
		wakeFD, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
		if err != nil {
			return fmt.Errorf("creating wakeup eventfd for process %d: %w", pid, err)
		}
		done := make(chan struct{})
		waiterDone := make(chan struct{})
		go func() {
			defer close(waiterDone)
			select {
			case <-ctx.Done():
				var buf [8]byte
				buf[0] = 1
				_, _ = unix.Write(wakeFD, buf[:])
			case <-done:
			}
		}()
		defer func() {
			close(done)
			<-waiterDone
			_ = unix.Close(wakeFD)
		}()
		fds = append(fds, unix.PollFd{Fd: int32(wakeFD), Events: unix.POLLIN})
	}

	for {
		n, err := unix.Poll(fds, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("waiting for process %d exit: %w", pid, err)
		}
		if n <= 0 {
			continue
		}
		if fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 {
			return nil
		}
		if len(fds) > 1 && fds[1].Revents != 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		}
	}
}
