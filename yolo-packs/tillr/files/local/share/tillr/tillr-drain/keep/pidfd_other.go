//go:build !linux && !darwin

package keep

import "golang.org/x/sys/unix"

func signalVerifiedProcess(int, string, unix.Signal, bool) (bool, error) {
	return false, unix.ENOSYS
}

func stopAndWaitProcess(int) {}
