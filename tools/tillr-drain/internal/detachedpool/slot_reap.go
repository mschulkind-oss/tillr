package detachedpool

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/procgroup"
)

// reapSlotProcessGroups SIGKILLs every live process group that has a member
// whose working directory is inside slotDir, so a released slot is not removed
// from under a running process. A group that procgroup.Check refuses (the
// caller's own, its parent's, or pgid 1 or less) is skipped, never signaled.
// Without /proc (non-Linux) there is nothing to scan and nothing is reaped.
func reapSlotProcessGroups(slotDir string) {
	if resolved, err := filepath.EvalSymlinks(slotDir); err == nil {
		slotDir = resolved
	}
	entries, err := os.ReadDir("/proc")
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		return
	}
	reaped := map[int]bool{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		cwd, err := os.Readlink(filepath.Join("/proc", entry.Name(), "cwd"))
		if err != nil || !pathWithin(cwd, slotDir) {
			continue
		}
		pgid, err := syscall.Getpgid(pid)
		if err != nil || reaped[pgid] {
			continue
		}
		reaped[pgid] = true
		// Kill runs procgroup.Check, so a refused group is returned unsignaled;
		// ESRCH means the group already exited.
		_ = procgroup.Kill(pgid)
	}
}

// pathWithin reports whether path is dir or lies beneath it.
func pathWithin(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}
