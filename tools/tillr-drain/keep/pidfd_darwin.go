//go:build darwin

package keep

import (
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

func signalVerifiedProcess(pid int, expectedStart string, sig unix.Signal, errOnMismatch bool) (bool, error) {
	info, ok := Process(pid)
	if !ok || info.State == "Z" {
		return true, nil
	}
	if expectedStart != "" && info.Start != expectedStart {
		if errOnMismatch {
			return false, errors.New("keeper identity changed; refusing to signal a reused PID")
		}
		return true, nil
	}
	// Recheck identity right before signaling.
	info, ok = Process(pid)
	if !ok || info.State == "Z" {
		return true, nil
	}
	if expectedStart != "" && info.Start != expectedStart {
		if errOnMismatch {
			return false, errors.New("keeper identity changed; refusing to signal a reused PID")
		}
		return true, nil
	}
	if err := unix.Kill(pid, sig); err != nil {
		if errors.Is(err, unix.ESRCH) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

func stopAndWaitProcess(pid int) {
	if _, ok := Process(pid); !ok {
		return
	}
	kq, err := unix.Kqueue()
	if err != nil {
		_ = unix.Kill(pid, unix.SIGTERM)
		return
	}
	defer unix.Close(kq)

	ev := unix.Kevent_t{
		Ident:  uint64(pid),
		Filter: unix.EVFILT_PROC,
		Flags:  unix.EV_ADD | unix.EV_ONESHOT,
		Fflags: unix.NOTE_EXIT,
	}
	_, regErr := unix.Kevent(kq, []unix.Kevent_t{ev}, nil, nil)
	_ = unix.Kill(pid, unix.SIGTERM)
	if regErr != nil {
		return
	}
	var out [1]unix.Kevent_t
	timeout := unix.NsecToTimespec(int64(200 * time.Millisecond))
	for {
		n, err := unix.Kevent(kq, nil, out[:], &timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n > 0 {
			return
		}
		if _, ok := Process(pid); !ok {
			return
		}
	}
}
