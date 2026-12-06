//go:build linux

package run

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func setChildSubreaper() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}

// reapSubreaperZombies reaps only the specific owned run PIDs (plus any zombie
// child of this process in runPGID) rather than Wait4(-1), so an in-process
// caller (such as parallel Go tests) never has unrelated child processes stolen
// from its own cmd.Wait calls.
func reapSubreaperZombies(runPGID int, pids map[int]struct{}) {
	if runPGID > 0 {
		selfPID := os.Getpid()
		if entries, err := os.ReadDir("/proc"); err == nil {
			for _, entry := range entries {
				zpid, err := strconv.Atoi(entry.Name())
				if err != nil || zpid <= 1 || zpid == selfPID {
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
