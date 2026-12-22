//go:build darwin

package stallwatch

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	procInfoCallPIDInfo = 2
	procPIDTaskInfo     = 4
	procTaskInfoSize    = 96
)

func darwinProcCPUNS(pid int) (uint64, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("invalid pid %d", pid)
	}
	var buf [procTaskInfoSize]byte
	n, _, errno := unix.Syscall6(
		unix.SYS_PROC_INFO,
		procInfoCallPIDInfo,
		uintptr(pid),
		procPIDTaskInfo,
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if errno != 0 {
		return 0, syscall.Errno(errno)
	}
	return decodeDarwinProcTaskInfo(buf[:n])
}

func startAccountedCommand(cmd *exec.Cmd, detector string) (func(int, *os.File) (watchSample, error), io.Closer, error) {
	if _, err := resolveStallDetector(detector); err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	sampler := accountingContinuity(func(pid int, log *os.File) (watchSample, error) {
		ns, cpuErr := darwinProcCPUNS(pid)
		reading, err := sampleOutput(log, ns, cpuErr)
		reading.CPUSource = "darwin proc_pidinfo"
		return reading, err
	})
	return sampler, nil, nil
}
