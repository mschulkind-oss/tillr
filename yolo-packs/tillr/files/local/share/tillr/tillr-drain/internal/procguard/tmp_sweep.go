package procguard

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const rootPIDNamespaceTarget = "pid:[4026531836]"

// SweepStaleTmpDirs removes /tmp/t[chr]-<pid>-* directories owned by the current UID
// whose <pid> is no longer present under /proc, leaving live-PID and foreign-UID
// directories untouched.
//
// Inside a lane worker (TILLR_RUN_ID set), a scenario sandbox (TILLR_FAKE_STATE_DIR set),
// or any nested Linux PID namespace (/proc/self/ns/pid != "pid:[4026531836]" or
// /proc/self/status NSpid has more than one column), /proc only lists PIDs from
// the inner namespace while /tmp may be shared with outer processes; sweeping there
// would delete live outer /tmp/t[chr]-<pid>-* directories and is skipped.
func SweepStaleTmpDirs(tmpRoot string) error {
	if os.Getenv("TILLR_RUN_ID") != "" || os.Getenv("TILLR_FAKE_STATE_DIR") != "" || inNestedPIDNamespace("/proc/self/ns/pid", "/proc/self/status") {
		return nil
	}
	return SweepStaleTmpDirsWith(tmpRoot, "/proc", os.Getuid(), nil)
}

func inNestedPIDNamespace(nsLinkPath, statusPath string) bool {
	if target, err := os.Readlink(nsLinkPath); err == nil {
		if pidNamespaceTargetIsNested(target) {
			return true
		}
	}
	data, err := os.ReadFile(statusPath)
	if err != nil {
		return false
	}
	return statusHasNestedPIDNamespace(string(data))
}

func pidNamespaceTargetIsNested(target string) bool {
	return strings.HasPrefix(target, "pid:[") && target != rootPIDNamespaceTarget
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
