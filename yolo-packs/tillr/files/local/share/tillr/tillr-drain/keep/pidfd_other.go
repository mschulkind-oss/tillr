//go:build !linux

package keep

import "golang.org/x/sys/unix"

func pidfdOpen(int) (int, error) {
	return -1, unix.ENOSYS
}

func pidfdSendSignal(int, unix.Signal) error {
	return unix.ENOSYS
}
