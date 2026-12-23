package gatespans

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"github.com/mschulkind-oss/tillr-gate/gate"
)

var heavyStepTmpSeq atomic.Uint64

func makeHeavyStepTmp(fallbackDir string) (string, *os.File, func()) {
	parent := gate.ResolveEphemeralDir(fallbackDir)
	// Reclaim Tier 1 even when space pressure makes this run spill to disk.
	tier1 := strings.TrimSpace(os.Getenv("TILLR_EPHEMERAL_DIR"))
	if tier1 == "" {
		tier1 = os.TempDir()
	}
	sweepHeavyStepTmp(parent)
	if filepath.Clean(tier1) != filepath.Clean(parent) {
		sweepHeavyStepTmp(tier1)
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", nil, nil
	}
	name := fmt.Sprintf("th-%d-%d", os.Getpid(), heavyStepTmpSeq.Add(1))
	dir := filepath.Join(parent, name)
	// Publish the final name only once its live lock is held.
	stage := filepath.Join(parent, ".stage-"+name)
	if err := os.Mkdir(stage, 0o700); err != nil {
		return "", nil, nil
	}
	keep := false
	defer func() {
		if !keep {
			_ = scratchclean.RemoveAllForce(stage)
		}
	}()
	lock, err := os.OpenFile(filepath.Join(stage, scratchclean.LiveLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", nil, nil
	}
	defer func() {
		if !keep {
			_ = lock.Close()
		}
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return "", nil, nil
	}
	if err := os.Rename(stage, dir); err != nil {
		return "", nil, nil
	}
	keep = true
	return dir, lock, sync.OnceFunc(func() {
		defer lock.Close()
		_ = scratchclean.RemoveAllForce(dir)
	})
}

func sweepHeavyStepTmp(parent string) {
	for _, key := range []string{"TILLR_NO_TMP_SWEEP", "TILLR_CONFINED_PID_NS", "TILLR_RUN_ID", "TILLR_RUN_TMPDIR", "TILLR_FAKE_STATE_DIR"} {
		if os.Getenv(key) != "" {
			return
		}
	}
	if procPID, err := os.Readlink("/proc/self"); err == nil && procPID != strconv.Itoa(os.Getpid()) {
		return // The visible /proc uses a different PID namespace.
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name, ok := strings.CutPrefix(entry.Name(), "th-")
		if !ok || !entry.IsDir() {
			continue
		}
		pidText, seqText, ok := strings.Cut(name, "-")
		pid, pidErr := strconv.ParseInt(pidText, 10, 32)
		seq, seqErr := strconv.ParseUint(seqText, 10, 64)
		if !ok || pidErr != nil || pid <= 0 || seqErr != nil || seq == 0 || name != fmt.Sprintf("%d-%d", pid, seq) {
			continue
		}
		if int(pid) != os.Getpid() {
			if syscall.Kill(int(pid), 0) != syscall.ESRCH {
				continue
			}
			// With a shared outer /proc, a PID invisible to kill can still own scratch.
			if _, err := os.Stat(filepath.Join("/proc", pidText)); !os.IsNotExist(err) {
				continue
			}
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Geteuid() {
			continue
		}
		sweepHeavyStepTmpDir(filepath.Join(parent, entry.Name()), info)
	}
}

func sweepHeavyStepTmpDir(dir string, info os.FileInfo) {
	lock, err := os.OpenFile(filepath.Join(dir, scratchclean.LiveLockName), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer lock.Close()
		if stat, err := lock.Stat(); err != nil || !stat.Mode().IsRegular() {
			return
		}
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return
		}
	} else if !os.IsNotExist(err) || time.Since(info.ModTime()) < scratchclean.DefaultStaleGrace {
		return
	}
	if current, err := os.Lstat(dir); err == nil && os.SameFile(info, current) {
		_ = scratchclean.RemoveAllForce(dir)
	}
}
