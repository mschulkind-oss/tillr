//go:build linux

package storelog

import "syscall"

// selfWriteBytes returns the cumulative filesystem bytes written by all live and
// exited threads of the current process (sig->oublock * 512), excluding waited-for
// child processes (sig->coublock, reported under RUSAGE_CHILDREN).
func selfWriteBytes() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return max(0, int64(ru.Oublock)*512)
}
