package procguard

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	tmpSweepInterval     = time.Minute
	goBuildGracePeriod   = 5 * time.Minute
	scopedTmpLegacyGrace = 10 * time.Minute
	tmpLiveLockName      = ".tillr-live.lock"
	tmpLegacyLockName    = ".lock"
)

// SweepStaleTmpDirs removes /tmp/t[chr]-<pid>-* directories owned by the current UID
// whose <pid> is no longer present under /proc (or whose heavy-proof scratch is
// unlocked and unreferenced) and whose live lock (.tillr-live.lock
// or legacy .lock) is not held (with legacy unlocked directories additionally gated by
// scopedTmpLegacyGrace so recent dirs from older binaries or the mkdir-to-flock window
// are not unlinked), and /tmp/go-build*,
// /tmp/tillr-drain-bin-*, /tmp/roll-lost-worker-*, and /tmp/tillr-drain-shared-*
// directories owned by the current UID that are older than goBuildGracePeriod and not
// referenced by any live process in /proc (via cwd, exe, or open fd), leaving live and
// foreign-UID directories untouched.
//
// Inside a lane worker (TILLR_RUN_ID or TILLR_RUN_TMPDIR set), a confined PID
// namespace (TILLR_CONFINED_PID_NS set; inside a private /proc mount, Linux
// /proc/self/status only shows one NSpid column), a test or caller that opted out
// (TILLR_NO_TMP_SWEEP set), a scenario sandbox (TILLR_FAKE_STATE_DIR set), or a
// nested Linux PID namespace sharing outer /proc (/proc/self/status NSpid has more
// than one column), /proc only lists PIDs from the inner namespace while /tmp may
// be shared with outer processes; sweeping there would delete live outer
// /tmp/t[chr]-<pid>-* directories and is skipped. Single-level container PID
// namespaces (one NSpid column) have their own matching /proc and /tmp and are swept.
func SweepStaleTmpDirs(tmpRoot string) error {
	return sweepStaleTmpDirs(tmpRoot, "/proc/self/status", "/proc")
}

func sweepStaleTmpDirs(tmpRoot, statusPath, procRoot string) error {
	if os.Getenv("TILLR_RUN_ID") != "" ||
		os.Getenv("TILLR_RUN_TMPDIR") != "" ||
		os.Getenv("TILLR_CONFINED_PID_NS") != "" ||
		os.Getenv("TILLR_NO_TMP_SWEEP") != "" ||
		os.Getenv("TILLR_FAKE_STATE_DIR") != "" ||
		inNestedPIDNamespace(statusPath) {
		return nil
	}
	return SweepStaleTmpDirsWith(tmpRoot, procRoot, os.Getuid(), nil)
}

// SweepStaleTmpDirsIfDue sweeps stale /tmp/t[chr]-<pid>-* directories at most once
// per tmpSweepInterval, using the shared process-CPU snapshot under mu.
// When tmpRoot is empty, it defaults to "/tmp" outside test binaries and skips
// inside *.test binaries so unrelated tests do not touch host /tmp.
func SweepStaleTmpDirsIfDue(mu *sync.Mutex, last **ProcessCPUSnapshot, tmpRoot string, now time.Time) error {
	return SweepStaleTmpDirsIfDueWith(mu, last, tmpRoot, now, SweepStaleTmpDirs)
}

// SweepStaleTmpDirsIfDueWith is the injectable-sweeper form of
// SweepStaleTmpDirsIfDue used by tests that supply an isolated /proc view.
func SweepStaleTmpDirsIfDueWith(mu *sync.Mutex, last **ProcessCPUSnapshot, tmpRoot string, now time.Time, sweep func(string) error) error {
	if tmpRoot == "" {
		if len(os.Args) > 0 && strings.HasSuffix(os.Args[0], ".test") {
			return nil
		}
		tmpRoot = defaultTmpPath
	}
	if !mu.TryLock() {
		return nil
	}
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
	return sweep(tmpRoot)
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
	return sweepStaleTmpDirsWith(tmpRoot, procRoot, uid, ownerUID, time.Now(), goBuildGracePeriod)
}

type staleTmpCandidate struct {
	path         string
	resolvedPath string
}

func sweepStaleTmpDirsWith(tmpRoot, procRoot string, uid int, ownerUID func(os.FileInfo) (int, bool), now time.Time, goBuildGrace time.Duration) error {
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
	cleanTmpRoot := filepath.Clean(tmpRoot)
	resolvedTmpRoot := evalSymlinksOrClean(cleanTmpRoot)

	var errs []error
	var ageGatedCandidates []staleTmpCandidate
	for _, entry := range entries {
		name := entry.Name()
		pid, isScoped := parseScopedTmpPID(name)
		isAgeGated := !isScoped && isAgeGatedTmpName(name)
		if !isScoped && !isAgeGated {
			continue
		}
		path := filepath.Join(cleanTmpRoot, name)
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
		if isScoped {
			_, ownerErr := os.Stat(filepath.Join(procRoot, strconv.Itoa(pid)))
			ownerGone := os.IsNotExist(ownerErr)
			heavy := strings.HasPrefix(name, "th-")
			if !ownerGone && (!heavy || ownerErr != nil) {
				continue
			}
			lock, files := acquireScopedTmpLocks(path)
			switch lock {
			case scopedTmpLockHeld:
				continue
			case scopedTmpLockAbsent:
				if !ownerGone || now.Sub(info.ModTime()) < scopedTmpLegacyGrace {
					continue
				}
			case scopedTmpLockReleased:
				if heavy && (runtime.GOOS != "linux" || heavyTmpReferenced(procRoot, path, filepath.Join(resolvedTmpRoot, name), files)) {
					releaseScopedTmpLocks(files)
					continue
				}
			}
			if err := os.RemoveAll(path); err != nil {
				errs = append(errs, err)
			}
			releaseScopedTmpLocks(files)
			continue
		}
		if now.Sub(info.ModTime()) < goBuildGrace {
			continue
		}
		ageGatedCandidates = append(ageGatedCandidates, staleTmpCandidate{
			path:         path,
			resolvedPath: filepath.Join(resolvedTmpRoot, name),
		})
	}
	if len(ageGatedCandidates) > 0 {
		live, err := findLiveTmpDirs(procRoot, ageGatedCandidates)
		if err != nil {
			errs = append(errs, err)
		} else {
			for _, cand := range ageGatedCandidates {
				if live[cand.path] {
					continue
				}
				if err := os.RemoveAll(cand.path); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

type scopedTmpLock int

const (
	scopedTmpLockAbsent scopedTmpLock = iota
	scopedTmpLockHeld
	scopedTmpLockReleased
)

// Hold the markers through removal so another sweeper or scratch user cannot
// acquire them between the proc check and removal.
func acquireScopedTmpLocks(dir string) (scopedTmpLock, []*os.File) {
	var locks []*os.File
	for _, name := range []string{tmpLiveLockName, tmpLegacyLockName} {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR, 0)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			releaseScopedTmpLocks(locks)
			return scopedTmpLockHeld, nil
		}
		locks = append(locks, f)
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			releaseScopedTmpLocks(locks)
			return scopedTmpLockHeld, nil
		}
	}
	if len(locks) == 0 {
		return scopedTmpLockAbsent, nil
	}
	return scopedTmpLockReleased, locks
}

func releaseScopedTmpLocks(locks []*os.File) {
	for _, f := range locks {
		_ = f.Close()
	}
}

func isAgeGatedTmpName(name string) bool {
	return strings.HasPrefix(name, "go-build") ||
		strings.HasPrefix(name, "tillr-drain-bin-") ||
		strings.HasPrefix(name, "roll-lost-worker-") ||
		strings.HasPrefix(name, "tillr-drain-shared-")
}

func evalSymlinksOrClean(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

func findLiveTmpDirs(procRoot string, candidates []staleTmpCandidate) (map[string]bool, error) {
	live := make(map[string]bool, len(candidates))
	procEntries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	markTarget := func(target string) {
		if target == "" {
			return
		}
		for _, cand := range candidates {
			if live[cand.path] {
				continue
			}
			if pathWithinTmpDir(target, cand.path) || (cand.resolvedPath != cand.path && pathWithinTmpDir(target, cand.resolvedPath)) {
				live[cand.path] = true
			}
		}
	}
	for _, pe := range procEntries {
		if len(live) == len(candidates) {
			break
		}
		pid, err := strconv.Atoi(pe.Name())
		if err != nil || pid <= 0 {
			continue
		}
		pidDir := filepath.Join(procRoot, pe.Name())
		markTarget(readProcLinkTarget(filepath.Join(pidDir, "cwd")))
		markTarget(readProcLinkTarget(filepath.Join(pidDir, "exe")))
		if len(live) == len(candidates) {
			break
		}
		fdDir := filepath.Join(pidDir, "fd")
		fdEntries, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fe := range fdEntries {
			markTarget(readProcLinkTarget(filepath.Join(fdDir, fe.Name())))
			if len(live) == len(candidates) {
				break
			}
		}
	}
	return live, nil
}

func readProcLinkTarget(linkPath string) string {
	target, err := os.Readlink(linkPath)
	if err != nil {
		return ""
	}
	target = strings.TrimSuffix(target, " (deleted)")
	if target == "" {
		return ""
	}
	return filepath.Clean(target)
}

func pathWithinTmpDir(target, dir string) bool {
	return target == dir || strings.HasPrefix(target, dir+string(filepath.Separator))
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

// heavyTmpReferenced treats incomplete proc inspection as a reference. ENOENT is
// normal for exited processes, closed fds, and links without a target (zombies).
func heavyTmpReferenced(procRoot, path, resolvedPath string, locks []*os.File) bool {
	ownLockFDs := make(map[string]bool, len(locks))
	for _, f := range locks {
		ownLockFDs[strconv.FormatUint(uint64(f.Fd()), 10)] = true
	}
	self := strconv.Itoa(os.Getpid())
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return true
	}
	matches := func(target string) bool {
		target = strings.TrimSuffix(target, " (deleted)")
		return pathWithinTmpDir(target, path) || pathWithinTmpDir(target, resolvedPath)
	}
	linkReferenced := func(path string) bool {
		target, err := os.Readlink(path)
		return (err != nil && !os.IsNotExist(err)) || matches(target)
	}
	for _, entry := range entries {
		if pid, err := strconv.Atoi(entry.Name()); err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(procRoot, entry.Name())
		if linkReferenced(filepath.Join(dir, "cwd")) || linkReferenced(filepath.Join(dir, "exe")) {
			return true
		}
		fdDir := filepath.Join(dir, "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil && !os.IsNotExist(err) {
			return true
		}
		for _, fd := range fds {
			if entry.Name() == self && ownLockFDs[fd.Name()] {
				continue
			}
			if linkReferenced(filepath.Join(fdDir, fd.Name())) {
				return true
			}
		}
		maps, err := os.Open(filepath.Join(dir, "maps"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return true
		}
		scan := bufio.NewScanner(maps)
		for scan.Scan() {
			line := scan.Text()
			// The first five fields contain no spaces; the pathname may.
			for range 5 {
				_, line, _ = strings.Cut(strings.TrimLeft(line, " "), " ")
			}
			target := strings.TrimLeft(line, " ")
			if matches(target) || matches(strings.ReplaceAll(target, `\012`, "\n")) {
				_ = maps.Close()
				return true
			}
		}
		_ = maps.Close()
		if scan.Err() != nil && !errors.Is(scan.Err(), syscall.ESRCH) {
			return true
		}
	}
	return false
}
