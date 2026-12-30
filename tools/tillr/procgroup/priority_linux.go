//go:build linux

package procgroup

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	ioprioWhoProcess = 1
	ioprioClassShift = 13
	ioprioDataMask   = (1 << ioprioClassShift) - 1
)

func processNice(pid int) (int, error) {
	raw, err := unix.Getpriority(unix.PRIO_PROCESS, pid)
	if err != nil {
		return 0, err
	}
	// Linux sys_getpriority returns 20 - nice (1..40 for nice 19..-20);
	// golang.org/x/sys/unix returns that raw kernel value without conversion.
	return 20 - raw, nil
}

func setPriority(pid, nice int) error {
	return unix.Setpriority(unix.PRIO_PROCESS, pid, nice)
}

type schedParam struct {
	schedPriority int32
}

func setBatchSchedule(pid int) error {
	param := schedParam{schedPriority: 0}
	_, _, errno := unix.Syscall(unix.SYS_SCHED_SETSCHEDULER, uintptr(pid), uintptr(unix.SCHED_BATCH), uintptr(unsafe.Pointer(&param)))
	if errno != 0 {
		return errno
	}
	return nil
}

func setIOPriority(pid, class, level int) error {
	ioprio := (class << ioprioClassShift) | (level & ioprioDataMask)
	_, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(pid), uintptr(ioprio))
	if errno != 0 {
		return errno
	}
	return nil
}

// ProcessIOPriority reads the Linux I/O scheduling class and priority level for
// pid (0 = current process). Returns ok=false if unsupported or unavailable.
func ProcessIOPriority(pid int) (class int, level int, ok bool) {
	r1, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, ioprioWhoProcess, uintptr(pid), 0)
	if errno != 0 {
		return 0, 0, false
	}
	v := int(r1)
	return v >> ioprioClassShift, v & ioprioDataMask, true
}
