//go:build darwin

package heavyrun

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/mschulkind-oss/tillr/procgroup"
	"golang.org/x/sys/unix"
)

const darwinSZomb = 5

type HeavyProcess struct {
	PID, Parent  int
	State, Start string
	pgid         int
}

func darwinProcStart(kp *unix.KinfoProc) string {
	return fmt.Sprintf("%d.%06d", kp.Proc.P_starttime.Sec, kp.Proc.P_starttime.Usec)
}

func heavyProcessDisappeared(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) || errors.Is(err, unix.EIO)
}

func ReadHeavyProcess(pid int) (HeavyProcess, error) {
	p := HeavyProcess{PID: pid}
	if pid <= 0 {
		return p, unix.ESRCH
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return p, err
	}
	state := "R"
	if kp.Proc.P_stat == darwinSZomb {
		state = "Z"
	}
	p.Parent = int(kp.Eproc.Ppid)
	p.pgid = int(kp.Eproc.Pgid)
	p.State = state
	p.Start = darwinProcStart(kp)
	return p, nil
}

// PrepareHeavyTree verifies Darwin KERN_PROC_PID process identity tracking.
// On Darwin, heavy_supervisor uses dedicated process groups and the pipe-EOF
// lifeline rather than Linux PR_SET_CHILD_SUBREAPER.
func PrepareHeavyTree() error {
	_, err := ReadHeavyProcess(os.Getpid())
	return err
}

func ReapWhileSupervising(started <-chan int) (stop func()) {
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-started:
		case <-done:
			return
		}
		<-done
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

func heavyTree() ([]HeavyProcess, error) {
	allSlice, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	all := make(map[int]HeavyProcess, len(allSlice))
	for i := range allSlice {
		kp := &allSlice[i]
		pid := int(kp.Proc.P_pid)
		if pid <= 0 {
			continue
		}
		state := "R"
		if kp.Proc.P_stat == darwinSZomb {
			state = "Z"
		}
		all[pid] = HeavyProcess{
			PID:    pid,
			Parent: int(kp.Eproc.Ppid),
			State:  state,
			Start:  darwinProcStart(kp),
			pgid:   int(kp.Eproc.Pgid),
		}
	}
	return ownedHeavyProcesses(all, os.Getpid()), nil
}

func ownedHeavyProcesses(all map[int]HeavyProcess, self int) []HeavyProcess {
	owned := []HeavyProcess{}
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
	return owned
}

func killHeavyProcess(p HeavyProcess, selfPgid int) error {
	current, err := ReadHeavyProcess(p.PID)
	if heavyProcessDisappeared(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.Start != p.Start || current.State == "Z" {
		return nil
	}
	if current.pgid > 1 && current.pgid != selfPgid {
		if kerr := procgroup.Signal(current.pgid, syscall.SIGKILL); kerr != nil && !errors.Is(kerr, syscall.ESRCH) && !errors.Is(kerr, procgroup.ErrRefused) {
			return kerr
		}
	}
	// Recheck identity immediately before signaling the PID directly.
	current, err = ReadHeavyProcess(p.PID)
	if heavyProcessDisappeared(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if current.Start != p.Start || current.State == "Z" {
		return nil
	}
	err = unix.Kill(p.PID, unix.SIGKILL)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	return err
}

func FinishHeavyTree() error {
	selfPgid := syscall.Getpgrp()
	for {
		children, err := heavyTree()
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := killHeavyProcess(child, selfPgid); err != nil {
				return err
			}
		}
		for {
			var status unix.WaitStatus
			pid, err := unix.Wait4(-1, &status, unix.WNOHANG, nil)
			if err == unix.ECHILD {
				return nil
			}
			if err == unix.EINTR {
				continue
			}
			if err != nil {
				return err
			}
			if pid == 0 {
				break
			}
		}
	}
}
