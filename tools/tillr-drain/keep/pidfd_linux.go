//go:build linux

package keep

import (
	"errors"

	"golang.org/x/sys/unix"
)

func pidfdOpen(pid int) (int, error) {
	return unix.PidfdOpen(pid, 0)
}

func pidfdSendSignal(fd int, sig unix.Signal) error {
	return unix.PidfdSendSignal(fd, sig, nil, 0)
}

func signalVerifiedProcess(pid int, expectedStart string, sig unix.Signal, errOnMismatch bool) (bool, error) {
	// Open a kernel process handle BEFORE checking birth time: even if the PID
	// is reused between verification and signaling, only this process is signaled.
	pidfd, err := pidfdOpen(pid)
	if err != nil {
		if errors.Is(err, unix.ESRCH) {
			return true, nil
		}
		return false, err
	}
	defer unix.Close(pidfd)

	info, ok := Process(pid)
	if !ok || info.State == "Z" {
		if errOnMismatch && !ok {
			return false, errors.New("keeper identity changed; refusing to signal a reused PID")
		}
		return true, nil
	}
	if expectedStart != "" && info.Start != expectedStart {
		if errOnMismatch {
			return false, errors.New("keeper identity changed; refusing to signal a reused PID")
		}
		return true, nil
	}
	if err := pidfdSendSignal(pidfd, sig); err != nil {
		if errors.Is(err, unix.ESRCH) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

func stopAndWaitProcess(pid int) {
	pidfd, err := pidfdOpen(pid)
	if err != nil {
		return
	}
	defer unix.Close(pidfd)
	_ = pidfdSendSignal(pidfd, unix.SIGTERM)
	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(fds, -1)
		if err == unix.EINTR {
			continue
		}
		return
	}
}
