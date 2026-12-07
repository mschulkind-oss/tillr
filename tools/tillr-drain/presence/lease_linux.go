//go:build linux

package presence

import (
	"fmt"
	"syscall"
)

func openForWritingLease(fd uintptr, path string) (StreamState, error) {
	for {
		_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETLEASE, syscall.F_RDLCK)
		switch errno {
		case 0:
			if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETLEASE, syscall.F_UNLCK); errno != 0 {
				return 0, fmt.Errorf("releasing the read lease on %s: %w", path, errno)
			}
			return StreamUnwritten, nil
		case syscall.EAGAIN:
			return StreamWritten, nil
		case syscall.EINTR:
			continue
		default:
			return 0, fmt.Errorf("taking a read lease on %s: %w", path, errno)
		}
	}
}
