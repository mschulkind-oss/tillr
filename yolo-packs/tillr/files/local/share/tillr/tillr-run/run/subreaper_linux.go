//go:build linux

package run

import (
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func setChildSubreaper() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}

const is64bit = int(^uint(0) >> 63)

// siginfoChild matches the Linux kernel struct siginfo layout for SIGCHLD/waitid.
type siginfoChild struct {
	Signo  int32
	Errno  int32
	Code   int32
	_      [is64bit]int32
	Pid    int32
	Uid    uint32
	Status int32
	_      [128 - (6+is64bit)*4]byte
}

// peekExitedChild inspects an exited child PID via waitid(P_ALL, 0, ..., WEXITED|WNOHANG|WNOWAIT)
// without reaping it. Returns (0, nil) when no exited child is waiting (including ECHILD).
func peekExitedChild() (int, error) {
	var si siginfoChild
	for {
		_, _, errno := unix.Syscall6(
			unix.SYS_WAITID,
			uintptr(unix.P_ALL),
			0,
			uintptr(unsafe.Pointer(&si)),
			uintptr(unix.WEXITED|unix.WNOHANG|unix.WNOWAIT),
			0,
			0,
		)
		if errno == unix.EINTR {
			continue
		}
		if errno == unix.ECHILD {
			return 0, nil
		}
		if errno != 0 {
			return 0, errno
		}
		return int(si.Pid), nil
	}
}

func reapOnePID(pid int) bool {
	if pid <= 0 {
		return false
	}
	for {
		var ws unix.WaitStatus
		wpid, err := unix.Wait4(pid, &ws, unix.WNOHANG, nil)
		if err == unix.EINTR {
			continue
		}
		return wpid > 0
	}
}

// reapUnownedZombies reaps exited children that are NOT protected by shouldSkip.
// Fast path peeks with waitid(P_ALL, ..., WEXITED|WNOHANG|WNOWAIT) so normal runs
// perform zero /proc directory scans. If waitid peeks a protected child (which stays
// unreaped because of WNOWAIT), we fall back to a single /proc scan to reap any
// other unprotected zombie children without spinning on the protected PID.
func reapUnownedZombies(shouldSkip func(pid int) bool) {
	for {
		pid, err := peekExitedChild()
		if err != nil || pid <= 0 {
			return
		}
		if shouldSkip(pid) {
			reapUnownedZombiesFromProc(shouldSkip)
			return
		}
		if !reapOnePID(pid) {
			reapUnownedZombiesFromProc(shouldSkip)
			return
		}
	}
}

func reapUnownedZombiesFromProc(shouldSkip func(pid int) bool) {
	selfPID := os.Getpid()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, entry := range entries {
		zpid, err := strconv.Atoi(entry.Name())
		if err != nil || zpid <= 1 || zpid == selfPID {
			continue
		}
		state, ppid, _, _, err := readProcStat(zpid)
		if err != nil || state != "Z" || ppid != selfPID {
			continue
		}
		if shouldSkip(zpid) {
			continue
		}
		reapOnePID(zpid)
	}
}

type subreaperManager struct {
	mu          sync.Mutex
	active      int
	protected   map[int]struct{}
	preExisting map[int]int
	stopCh      chan struct{}
	doneCh      chan struct{}
}

var subreaper = &subreaperManager{
	protected:   map[int]struct{}{},
	preExisting: map[int]int{},
}

func (m *subreaperManager) startLocked() {
	stop := make(chan struct{})
	done := make(chan struct{})
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGCHLD)
	m.stopCh = stop
	m.doneCh = done
	go func() {
		defer close(done)
		defer signal.Stop(sigCh)
		m.reap()
		for {
			select {
			case <-sigCh:
				m.reap()
			case <-stop:
				m.reap()
				return
			}
		}
	}()
}

func (m *subreaperManager) stopLocked() <-chan struct{} {
	stop := m.stopCh
	done := m.doneCh
	m.stopCh = nil
	m.doneCh = nil
	if stop != nil {
		close(stop)
	}
	return done
}

func (m *subreaperManager) reap() {
	selfPID := os.Getpid()
	selfPgid := syscall.Getpgrp()
	m.mu.Lock()
	defer m.mu.Unlock()
	reapUnownedZombies(func(pid int) bool {
		if _, ok := m.protected[pid]; ok {
			return true
		}
		if m.preExisting[pid] > 0 {
			return true
		}
		state, ppid, pgid, _, err := readProcStat(pid)
		if err != nil || state != "Z" || ppid != selfPID {
			return true
		}
		// Plain direct exec.Command children (without Setpgid/Setsid) inherit
		// selfPgid; never steal them from another goroutine's cmd.Wait.
		return pgid == selfPgid
	})
}

// startSubreaperCmd starts cmd while holding the subreaper mutex so cmd.Process.Pid
// is registered as a protected direct child before the SIGCHLD reaper can observe it.
// The returned release function MUST be called after cmd.Wait() completes.
func startSubreaperCmd(cmd *exec.Cmd, preExisting map[int]bool) (release func(), err error) {
	subreaper.mu.Lock()
	err = cmd.Start()
	if err != nil {
		subreaper.mu.Unlock()
		return func() {}, err
	}
	pid := cmd.Process.Pid
	subreaper.protected[pid] = struct{}{}
	for p := range preExisting {
		subreaper.preExisting[p]++
	}
	subreaper.active++
	if subreaper.active == 1 {
		subreaper.startLocked()
	}
	subreaper.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			subreaper.mu.Lock()
			delete(subreaper.protected, pid)
			for p := range preExisting {
				if subreaper.preExisting[p] <= 1 {
					delete(subreaper.preExisting, p)
				} else {
					subreaper.preExisting[p]--
				}
			}
			subreaper.active--
			var stopDone <-chan struct{}
			if subreaper.active == 0 {
				stopDone = subreaper.stopLocked()
			}
			subreaper.mu.Unlock()
			if stopDone != nil {
				<-stopDone
			}
		})
	}, nil
}

// reapSubreaperZombies reaps only the specific owned run PIDs (plus any zombie
// child of this process in runPGID) rather than Wait4(-1), so an in-process
// caller (such as parallel Go tests) never has unrelated child processes stolen
// from its own cmd.Wait calls.
func reapSubreaperZombies(runPGID int, pids map[int]struct{}) {
	subreaper.mu.Lock()
	defer subreaper.mu.Unlock()
	if runPGID > 0 {
		selfPID := os.Getpid()
		if entries, err := os.ReadDir("/proc"); err == nil {
			for _, entry := range entries {
				zpid, err := strconv.Atoi(entry.Name())
				if err != nil || zpid <= 1 || zpid == selfPID {
					continue
				}
				if _, protected := subreaper.protected[zpid]; protected {
					continue
				}
				state, ppid, pgid, _, err := readProcStat(zpid)
				if err != nil || state != "Z" || ppid != selfPID || pgid != runPGID {
					continue
				}
				pids[zpid] = struct{}{}
			}
		}
	}
	for pid := range pids {
		if pid <= 0 {
			continue
		}
		if _, protected := subreaper.protected[pid]; protected {
			continue
		}
		for {
			var ws unix.WaitStatus
			wpid, err := unix.Wait4(pid, &ws, unix.WNOHANG, nil)
			if err == unix.EINTR {
				continue
			}
			if wpid > 0 || err == unix.ECHILD {
				delete(pids, pid)
			}
			break
		}
	}
}
