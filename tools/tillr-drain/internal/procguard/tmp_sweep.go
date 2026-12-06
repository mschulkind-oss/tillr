package procguard

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const tmpSweepInterval = time.Minute

// SweepStaleTmpDirs removes /tmp/t[chr]-<pid>-* directories owned by the current UID
// whose <pid> is no longer present under /proc, leaving live-PID and foreign-UID
// directories untouched.
//
// Inside a lane worker (TILLR_RUN_ID set), a scenario sandbox (TILLR_FAKE_STATE_DIR set),
// or a nested Linux PID namespace (/proc/self/status NSpid has more than one column),
// /proc only lists PIDs from the inner namespace while /tmp may be shared with outer
// processes; sweeping there would delete live outer /tmp/t[chr]-<pid>-* directories and
// is skipped. Single-level container PID namespaces (one NSpid column) have their own
// matching /proc and /tmp and are swept.
func SweepStaleTmpDirs(tmpRoot string) error {
	return sweepStaleTmpDirs(tmpRoot, "/proc/self/status", "/proc")
}

func sweepStaleTmpDirs(tmpRoot, statusPath, procRoot string) error {
	if os.Getenv("TILLR_RUN_ID") != "" || os.Getenv("TILLR_FAKE_STATE_DIR") != "" || inNestedPIDNamespace(statusPath) {
		return nil
	}
	return SweepStaleTmpDirsWith(tmpRoot, procRoot, os.Getuid(), nil)
}

// SweepStaleTmpDirsIfDue sweeps stale /tmp/t[chr]-<pid>-* directories at most once
// per tmpSweepInterval, using the shared process-CPU snapshot under mu.
// When tmpRoot is empty, it defaults to "/tmp" outside test binaries and skips
// inside *.test binaries so unrelated tests do not touch host /tmp.
func SweepStaleTmpDirsIfDue(mu *sync.Mutex, last **ProcessCPUSnapshot, tmpRoot string, now time.Time) error {
	if tmpRoot == "" {
		if len(os.Args) > 0 && strings.HasSuffix(os.Args[0], ".test") {
			return nil
		}
		tmpRoot = defaultTmpPath
	}
	mu.Lock()
	if *last == nil {
		*last = &ProcessCPUSnapshot{at: now.UTC()}
	}
	snap := *last
	at := now.UTC()
	if !snap.hasTmpSweepBaseline {
		snap.lastTmpSweepAt = at
		snap.hasTmpSweepBaseline = true
		mu.Unlock()
		return nil
	}
	if at.Sub(snap.lastTmpSweepAt) < tmpSweepInterval {
		mu.Unlock()
		return nil
	}
	snap.lastTmpSweepAt = at
	mu.Unlock()
	return SweepStaleTmpDirs(tmpRoot)
}

func inNestedPIDNamespace(statusPath string) bool {
	data, err := os.ReadFile(statusPath)
	if err != nil {
		return false
	}
	return statusHasNestedPIDNamespace(string(data))
}

func statusHasNestedPIDNamespace(status string) bool {
	for _, line := range strings.Split(status, "\n") {
		if !strings.HasPrefix(line, "NSpid:") {
			continue
		}
		return len(strings.Fields(strings.TrimPrefix(line, "NSpid:"))) > 1
	}
	return false
}

// SweepStaleTmpDirsWith is the testable form of SweepStaleTmpDirs. When ownerUID
// is nil, ownership is read from syscall.Stat_t.Uid.
func SweepStaleTmpDirsWith(tmpRoot, procRoot string, uid int, ownerUID func(os.FileInfo) (int, bool)) error {
	if tmpRoot == "" {
		tmpRoot = "/tmp"
	}
	if procRoot == "" {
		procRoot = "/proc"
	}
	if ownerUID == nil {
		ownerUID = statOwnerUID
	}
	entries, err := os.ReadDir(tmpRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		pid, ok := parseScopedTmpPID(entry.Name())
		if !ok {
			continue
		}
		path := filepath.Join(tmpRoot, entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			errs = append(errs, err)
			continue
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		entryUID, ok := ownerUID(info)
		if !ok || entryUID != uid {
			continue
		}
		if _, err := os.Stat(filepath.Join(procRoot, strconv.Itoa(pid))); !os.IsNotExist(err) {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func parseScopedTmpPID(name string) (int, bool) {
	if len(name) < 5 || name[0] != 't' || name[2] != '-' {
		return 0, false
	}
	switch name[1] {
	case 'c', 'h', 'r':
	default:
		return 0, false
	}
	rest := name[3:]
	pidPart, _, ok := strings.Cut(rest, "-")
	if !ok || pidPart == "" {
		return 0, false
	}
	pid, err := strconv.Atoi(pidPart)
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func statOwnerUID(info os.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
