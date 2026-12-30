//go:build !linux

package procgroup

import "syscall"

func processNice(pid int) (int, error) {
	return syscall.Getpriority(syscall.PRIO_PROCESS, pid)
}

func setPriority(pid, nice int) error {
	return syscall.Setpriority(syscall.PRIO_PROCESS, pid, nice)
}

func setBatchSchedule(int) error {
	return nil
}

func setIOPriority(int, int, int) error {
	return nil
}

// ProcessIOPriority is Linux-only; on other platforms it reports unavailable.
func ProcessIOPriority(int) (int, int, bool) {
	return 0, 0, false
}
