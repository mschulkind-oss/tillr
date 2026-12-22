//go:build linux

package heavyrun

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Linux child adoption makes this process the parent of abandoned descendants,
// even when the judging program starts checks in separate sessions. The kernel preserves
// that ownership while the original drain process is gone.
func PrepareHeavyTree() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return err
	}
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.PidfdSendSignal(fd, 0, nil, 0); err != nil {
		return err
	}
	_, err = heavyTree()
	return err
}

// siginfoPID reads si_pid, the first field of the union that follows si_signo, si_errno
// and si_code, aligned to a pointer.
func siginfoPID(info *unix.Siginfo) int {
	word := unsafe.Sizeof(uintptr(0))
	offset := (3*unsafe.Sizeof(int32(0)) + word - 1) &^ (word - 1)
	return int(*(*int32)(unsafe.Add(unsafe.Pointer(info), offset)))
}

// reapAdoptedOrphans reaps every exited child of this supervisor except direct, the
// supervised command, whose exit status is the command's verdict and belongs to its own
// Wait. It scans every child rather than the first exited one, so an unrelated zombie
// cannot mask an owned one, and it skips every child in the supervisor's own process
// group: the supervisor may share its process with unrelated children (a test binary runs
// many parallel commands), and those belong to their own Wait. Reaping one makes that
// Wait fail with ECHILD.
func reapAdoptedOrphans(direct int) error {
	all, err := readHeavyTable()
	if err != nil {
		return err
	}
	self, group := os.Getpid(), unix.Getpgrp()
	for _, p := range all {
		if p.Parent != self || p.PID == direct || p.PGID == group || p.State != "Z" {
			continue
		}
		if _, err := reapHeavyZombie(p.PID); err != nil {
			return err
		}
	}
	return nil
}

// reapHeavyZombie reaps pid if it has exited and reports whether it did. ECHILD means
// someone else already reaped it, and EINTR means the next pass will see it again.
func reapHeavyZombie(pid int) (bool, error) {
	var status unix.WaitStatus
	reaped, err := unix.Wait4(pid, &status, unix.WNOHANG, nil)
	if err == unix.EINTR || err == unix.ECHILD {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return reaped == pid, nil
}

// reapWhileSupervising reaps adopted orphans on every SIGCHLD while the command runs.
// A child subreaper is the parent of every orphan its command leaves, and an orphan it
// does not wait for stays a zombie: on 2026-11-18 one supervisor of a heavy gate run
// held 6,408 of them. Nothing is reaped until started names the direct child, which a
// failed start never does. The returned stop ends the loop and waits for it.
func ReapWhileSupervising(started <-chan int) (stop func()) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, unix.SIGCHLD)
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		defer signal.Stop(signals)
		var direct int
		select {
		case direct = <-started:
		case <-done:
			return
		}
		for {
			if err := reapAdoptedOrphans(direct); err != nil {
				fmt.Fprintln(os.Stderr, "heavy supervisor: reaping adopted processes:", err)
			}
			select {
			case <-signals:
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); <-finished }
}
func HeavySupervisorIdentity() (int, string, error) {
	p, err := ReadHeavyProcess(os.Getpid())
	return p.PID, p.Start, err
}

func HeavyProcessStartTicks(pid int) (string, error) {
	p, err := ReadHeavyProcess(pid)
	return p.Start, err
}

// HeavySupervisorRunning reports whether the supervisor incarnation (pid, startTicks)
// is still running. A reused PID has a different start_ticks, and a zombie has
// already closed its descriptors and ended execution.
func HeavySupervisorRunning(pid int, startTicks string) (bool, error) {
	p, err := ReadHeavyProcess(pid)
	if heavyProcessDisappeared(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if p.Start != startTicks || p.State == "Z" {
		return false, nil
	}
	return true, nil
}

type HeavyProcess struct {
	PID, Parent, PGID int
	State, Start      string
}

// heavyProcessDisappeared distinguishes a process that exited during observation
// from a failure to inspect it. Both absent /proc entries and ESRCH mean it exited.
func heavyProcessDisappeared(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH)
}

func ReadHeavyProcess(pid int) (HeavyProcess, error) {
	p := HeavyProcess{PID: pid}
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return p, err
	}
	text := string(raw)
	end := strings.LastIndex(text, ")")
	if end < 0 {
		return p, fmt.Errorf("process %d has no lifetime fields", pid)
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 20 {
		return p, fmt.Errorf("process %d has incomplete lifetime fields", pid)
	}
	p.Parent, err = strconv.Atoi(fields[1])
	if err != nil {
		return p, err
	}
	p.PGID, err = strconv.Atoi(fields[2])
	p.State, p.Start = fields[0], fields[19]
	return p, err
}

// readHeavyTable snapshots every process in /proc, skipping those that exit mid-read.
func readHeavyTable() (map[int]HeavyProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	all := map[int]HeavyProcess{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		p, err := ReadHeavyProcess(pid)
		if heavyProcessDisappeared(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		all[pid] = p
	}
	return all, nil
}

// supervisedTree lists the processes this supervisor owns: descendants whose ancestry
// reaches it without passing through a process in group (the supervisor's own group).
func supervisedTree(group int) ([]HeavyProcess, error) {
	all, err := readHeavyTable()
	if err != nil {
		return nil, err
	}
	self := os.Getpid()
	owned := []HeavyProcess{}
	for _, p := range all {
		if p.PGID == group {
			continue
		}
		seen := map[int]bool{}
		ancestor := p.Parent
		for ancestor > 0 && !seen[ancestor] {
			if ancestor == self {
				owned = append(owned, p)
				break
			}
			seen[ancestor] = true
			parent, ok := all[ancestor]
			if !ok || parent.PGID == group {
				break
			}
			ancestor = parent.Parent
		}
	}
	return owned, nil
}

func heavyTree() ([]HeavyProcess, error) {
	all, err := readHeavyTable()
	if err != nil {
		return nil, err
	}
	owned := []HeavyProcess{}
	self := os.Getpid()
	for _, p := range all {
		seen := map[int]bool{}
		ancestor := p.Parent
		for ancestor > 0 && !seen[ancestor] {
			if ancestor == self {
				owned = append(owned, p)
				break
			}
			seen[ancestor] = true
			parent, ok := all[ancestor]
			if !ok {
				break
			}
			ancestor = parent.Parent
		}
	}
	return owned, nil
}
func killHeavyProcess(p HeavyProcess) error {
	// A pidfd addresses one process incarnation, not a PID that could be reused
	// between observation and signaling. Recheck its birth time after opening it.
	fd, err := unix.PidfdOpen(p.PID, 0)
	if err == unix.ESRCH {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	current, err := ReadHeavyProcess(p.PID)
	if heavyProcessDisappeared(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.Start != p.Start {
		return nil
	}
	err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	if err == unix.ESRCH {
		return nil
	}
	return err
}

// FinishHeavyTree kills every process the supervisor owns and reaps every exited child
// it owns, then returns once none remain. Owned means a descendant whose ancestry reaches
// this supervisor without passing through its process group. An unrelated sibling in that
// group, and anything under it, is left to its own owner's Wait. Each pass scans all
// children, so an unrelated zombie never masks an owned one.
func FinishHeavyTree() error {
	group := unix.Getpgrp()
	for {
		owned, err := supervisedTree(group)
		if err != nil {
			return err
		}
		for _, p := range owned {
			if err := killHeavyProcess(p); err != nil {
				return err
			}
		}
		reaped, err := reapExitedChildren(group)
		if err != nil {
			return err
		}
		// Nothing owned and nothing reapable is the acknowledgement that the tree is
		// finished. Adoption can race a snapshot while parents exit, so the pass repeats.
		if len(owned) == 0 && reaped == 0 {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// reapExitedChildren reaps every exited child of this supervisor outside group and
// reports how many it reaped.
func reapExitedChildren(group int) (int, error) {
	all, err := readHeavyTable()
	if err != nil {
		return 0, err
	}
	self := os.Getpid()
	reaped := 0
	for _, p := range all {
		if p.Parent != self || p.PGID == group || p.State != "Z" {
			continue
		}
		pid, err := reapHeavyZombie(p.PID)
		if err != nil {
			return reaped, err
		}
		if pid {
			reaped++
		}
	}
	return reaped, nil
}
