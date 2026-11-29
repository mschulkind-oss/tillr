// Package procgroup is the one place tillr sends a signal to a process group.
//
// A group signal is kill(-pgid, sig). With pgid 1 that is kill(-1, sig), which
// reaches every process the caller may signal: in a container running as root,
// every process in it. With pgid 0 or a negative value the sign flips and the
// call means something else again. So no other package calls syscall.Kill with
// a zero or negative pid; the scan test in this package fails the build if one
// does.
package procgroup

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ErrRefused is returned, with no signal sent, when a group is one this
// package will not signal.
var ErrRefused = errors.New("procgroup: refusing to signal this process group")

// ErrNotSessionLeader is returned by KillOwnGroup when the caller does not lead
// its own session and process group.
var ErrNotSessionLeader = errors.New("procgroup: caller does not lead its own session and process group")

var (
	kill    = syscall.Kill
	getpid  = os.Getpid
	getppid = os.Getppid
	getpgid = syscall.Getpgid
	getsid  = sessionID
)

// Check reports why pgid may not be signaled: a pgid of 1 or less, the
// caller's own group, or the caller's parent's group. It returns nil when the
// group is fair game.
func Check(pgid int) error {
	if pgid <= 1 {
		return fmt.Errorf("%w: pgid %d", ErrRefused, pgid)
	}
	if own, err := getpgid(0); err == nil && own == pgid {
		return fmt.Errorf("%w: pgid %d is the caller's own group", ErrRefused, pgid)
	}
	if parent, err := getpgid(getppid()); err == nil && parent == pgid {
		return fmt.Errorf("%w: pgid %d is the caller's parent's group", ErrRefused, pgid)
	}
	return nil
}

// Signal sends sig to every member of process group pgid after Check. Signal 0
// probes for members without signaling them.
func Signal(pgid int, sig syscall.Signal) error {
	if err := Check(pgid); err != nil {
		return err
	}
	return kill(-pgid, sig)
}

// Kill sends SIGKILL to process group pgid after Check.
func Kill(pgid int) error { return Signal(pgid, syscall.SIGKILL) }

// KillOwnGroup sends SIGKILL to the caller's own process group, for a
// supervisor that must take its group down with it. It refuses unless the
// caller leads its own session and group, so it can never reach a group shared
// with a parent or with anything else.
func KillOwnGroup() error {
	pid := getpid()
	if pid <= 1 {
		return fmt.Errorf("%w: pid %d", ErrNotSessionLeader, pid)
	}
	if sid, err := getsid(0); err != nil || sid != pid {
		return ErrNotSessionLeader
	}
	if pgid, err := getpgid(0); err != nil || pgid != pid {
		return ErrNotSessionLeader
	}
	return kill(-pid, syscall.SIGKILL)
}

// LeadsOwnSession reports whether the caller leads its own session and group.
func LeadsOwnSession() bool {
	pid := getpid()
	if pid <= 1 {
		return false
	}
	sid, err := getsid(0)
	if err != nil || sid != pid {
		return false
	}
	pgid, err := getpgid(0)
	return err == nil && pgid == pid
}

// SwapKillForTest replaces the kill call and returns a restore function. Tests
// use it to prove that no signal is sent.
func SwapKillForTest(fn func(pid int, sig syscall.Signal) error) (restore func()) {
	old := kill
	kill = fn
	return func() { kill = old }
}

// sessionID returns the session ID of pid (0 means the caller). The syscall
// package has no Getsid wrapper.
func sessionID(pid int) (int, error) {
	sid, _, errno := syscall.RawSyscall(syscall.SYS_GETSID, uintptr(pid), 0, 0)
	if errno != 0 {
		return 0, errno
	}
	return int(sid), nil
}
