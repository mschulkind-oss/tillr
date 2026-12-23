//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package planner

import "syscall"

func processCPUNS() uint64 {
	var r syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return 0
	}
	return uint64(r.Utime.Sec)*1e9 + uint64(r.Utime.Usec)*1e3 + uint64(r.Stime.Sec)*1e9 + uint64(r.Stime.Usec)*1e3
}
