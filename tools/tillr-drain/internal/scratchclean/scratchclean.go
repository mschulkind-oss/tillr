package scratchclean

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// LiveLockName is the advisory flock file held inside active temp directories.
	LiveLockName = ".tillr-live.lock"
	// DefaultStaleGrace is the minimum age before an unlocked legacy directory
	// (without LiveLockName) is considered stale and safe to sweep.
	DefaultStaleGrace = 10 * time.Minute
)

// RemoveAllForce removes path and its contents, relaxing read-only permissions
// on files and directories if an initial os.RemoveAll fails.
func RemoveAllForce(path string) error {
	if path == "" {
		return nil
	}
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			_ = os.Chmod(p, 0o700)
			return nil
		}
		if d != nil && d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// MkdirTempLocked creates root if needed, creates a temp directory matching
// pattern via os.MkdirTemp, and holds an exclusive non-blocking flock on
// LiveLockName inside it until the returned cleanup function is called.
// The cleanup function is idempotent and removes the directory with RemoveAllForce.
func MkdirTempLocked(root, pattern string) (string, func(), error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp(root, pattern)
	if err != nil {
		return "", nil, err
	}
	var lockFile *os.File
	lockPath := filepath.Join(dir, LiveLockName)
	if f, lerr := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600); lerr == nil {
		if ferr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); ferr == nil {
			lockFile = f
		} else {
			_ = f.Close()
		}
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			if lockFile != nil {
				_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
				_ = lockFile.Close()
			}
			_ = RemoveAllForce(dir)
		})
	}
	return dir, cleanup, nil
}

// SweepStaleDirs removes stale directories under root whose names start with any
// prefix in prefixes. A matching directory is removed if:
//   - it contains LiveLockName and the flock is not held (owning process exited), or
//   - it has no LiveLockName and its mtime is at least grace older than now.
//
// Active directories with a held LiveLockName, symlinks, non-directories,
// non-matching names, and any exact name listed in keep are left untouched.
func SweepStaleDirs(root string, prefixes []string, now time.Time, grace time.Duration, keep ...string) error {
	if root == "" || len(prefixes) == 0 {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if !hasAnyPrefix(name, prefixes) {
			continue
		}
		if slices.Contains(keep, name) {
			continue
		}
		path := filepath.Join(root, name)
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
		lockPath := filepath.Join(path, LiveLockName)
		f, lerr := os.OpenFile(lockPath, os.O_RDWR, 0)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				if now.Sub(info.ModTime()) < grace {
					continue
				}
				if rerr := RemoveAllForce(path); rerr != nil {
					errs = append(errs, rerr)
				}
			}
			continue
		}
		ferr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if ferr != nil {
			_ = f.Close()
			continue
		}
		if rerr := RemoveAllForce(path); rerr != nil {
			errs = append(errs, rerr)
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	return errors.Join(errs...)
}

// SweepRootOnce sweeps stale directories under root at most once per process
// for each distinct clean root path recorded in swept.
func SweepRootOnce(swept *sync.Map, root string, prefixes []string) {
	if swept == nil || root == "" || len(prefixes) == 0 {
		return
	}
	cleanRoot := filepath.Clean(root)
	if _, loaded := swept.LoadOrStore(cleanRoot, struct{}{}); loaded {
		return
	}
	_ = SweepStaleDirs(cleanRoot, prefixes, time.Now(), DefaultStaleGrace)
}

func hasAnyPrefix(name string, prefixes []string) bool {
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
