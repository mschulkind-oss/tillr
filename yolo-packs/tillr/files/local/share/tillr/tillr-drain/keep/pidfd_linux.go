//go:build linux

package keep

import "golang.org/x/sys/unix"

func pidfdOpen(pid int) (int, error) {
	return unix.PidfdOpen(pid, 0)
}

func pidfdSendSignal(fd int, sig unix.Signal) error {
	return unix.PidfdSendSignal(fd, sig, nil, 0)
}
