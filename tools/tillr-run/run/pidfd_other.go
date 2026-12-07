//go:build !linux

package run

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func pidfdOpen(int) (int, error) {
	return -1, unix.ENOSYS
}

func pidfdSendSignal(int, syscall.Signal) error {
	return unix.ENOSYS
}
