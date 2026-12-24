// Package tmpspill keeps a run's temp directories off /tmp when /tmp is short of space.
package tmpspill

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

// RootEnv names the parent-only directory that per-run tmp dirs are created in instead of
// /tmp. It is read by tillr-run itself and is not exported to child processes.
const RootEnv = "TILLR_RUN_TMP_ROOT"

// MinFreeBytesEnv names the parent-only floor, in bytes, below which /tmp counts as short.
// It is read by tillr-run itself and is not exported to child processes.
const MinFreeBytesEnv = "TILLR_TMP_MIN_FREE_BYTES"

const (
	sysTmp         = "/tmp"
	defaultMinFree = 2 << 30
	maxTMPDIRBytes = 72 // keeps a Unix socket path (sun_path) under TMPDIR usable
)

// SpillDirEnv names the operator-chosen spill root. It wins over every other spill root.
const SpillDirEnv = "TILLR_TMP_SPILL_DIR"

// DurableDirEnv names the run's durable scratch directory; its tillr-tmp child is the second spill root.
const DurableDirEnv = "YOLO_DURABLE_DIR"

// FreeSpaceFn reports the bytes unprivileged writers can still use on the filesystem holding
// dir. Tests replace it so pressure is decided without touching the real /tmp.
var FreeSpaceFn = statfsFreeBytes

func statfsFreeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

type tempRootStatus struct {
	freeBytes  uint64
	inodes     uint64
	freeInodes uint64
	device     uint64
}

var tempRootStatusFn = statfsTempRootStatus

func statfsTempRootStatus(dir string) (tempRootStatus, error) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		if err == nil {
			err = fmt.Errorf("%s is not a directory", dir)
		}
		return tempRootStatus{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return tempRootStatus{}, fmt.Errorf("%s has no filesystem identity", dir)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return tempRootStatus{}, err
	}
	return tempRootStatus{
		freeBytes:  uint64(st.Bavail) * uint64(st.Bsize),
		inodes:     uint64(st.Files),
		freeInodes: uint64(st.Ffree),
		device:     uint64(stat.Dev),
	}, nil
}

// RunRoot is the directory per-run tmp dirs are created in. Explicit per-run, Tier-1,
// and TMPDIR settings win. Otherwise /var/tmp is used when it is a distinct writable
// filesystem with more free bytes and at least as much inode headroom as /tmp.
func RunRoot() string {
	for _, key := range []string{RootEnv, "TILLR_EPHEMERAL_DIR", "TMPDIR"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return preferredTempRoot(sysTmp, "/var/tmp")
}

// writableDirFn reports whether dir is an existing, unprivileged-writable directory. Tests replace
// it so RunRoot's choice never depends on the real /tmp or /var/tmp being writable at that moment.
var writableDirFn = writableExistingDirectory

func preferredTempRoot(primary, alternate string) string {
	if !writableDirFn(primary) || !writableDirFn(alternate) {
		return primary
	}
	primaryStatus, primaryErr := tempRootStatusFn(primary)
	alternateStatus, alternateErr := tempRootStatusFn(alternate)
	if primaryErr != nil || alternateErr != nil || primaryStatus.device == alternateStatus.device {
		return primary
	}
	if alternateStatus.freeBytes <= primaryStatus.freeBytes {
		return primary
	}
	if primaryStatus.inodes != 0 && alternateStatus.inodes != 0 && alternateStatus.freeInodes < primaryStatus.freeInodes {
		return primary
	}
	return alternate
}

func writableExistingDirectory(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir() && ensureWritable(dir) == nil
}

// MinFreeBytes is the /tmp free-space floor: MinFreeBytesEnv when it parses, else 2 GiB.
func MinFreeBytes() uint64 {
	if v, err := strconv.ParseUint(strings.TrimSpace(os.Getenv(MinFreeBytesEnv)), 10, 64); err == nil {
		return v
	}
	return defaultMinFree
}

// ErrNoRoom reports that /tmp and the spill root both lack MinFreeBytes, so a run's temp dirs
// have nowhere to go. It is an infrastructure condition, not a fault in the work being run.
var ErrNoRoom = errors.New("no free space for temp dirs")

// ErrNoSpillRoot reports that no spill root outside .tillr and .pool-lanes could be resolved.
var ErrNoSpillRoot = errors.New("no usable spill root outside .tillr and .pool-lanes")

// ResolveSpillDir returns the directory spill dirs are created in. It tries, in order:
// TILLR_TMP_SPILL_DIR, $YOLO_DURABLE_DIR/tillr-tmp, $XDG_CACHE_HOME/tillr/tmp, and
// $HOME/.cache/tillr/tmp. The first candidate that is absolute, non-empty, and has no
// .tillr or .pool-lanes path segment wins. Spill dirs never depend on the repository or
// workdir, so a repoRoot inside .tillr/items/ cannot pull them into the protected store.
func ResolveSpillDir() (string, error) {
	candidates := []string{os.Getenv(SpillDirEnv)}
	if d := os.Getenv(DurableDirEnv); d != "" {
		candidates = append(candidates, filepath.Join(d, "tillr-tmp"))
	}
	if c := os.Getenv("XDG_CACHE_HOME"); c != "" {
		candidates = append(candidates, filepath.Join(c, "tillr", "tmp"))
	}
	if h := os.Getenv("HOME"); h != "" {
		candidates = append(candidates, filepath.Join(h, ".cache", "tillr", "tmp"))
	}
	for _, c := range candidates {
		usable, ok := usableSpillRoot(c)
		if !ok {
			continue
		}
		if ensureWritable(usable) != nil {
			continue
		}
		return usable, nil
	}
	return "", ErrNoSpillRoot
}

// usableSpillRoot returns the symlink-resolved absolute form of dir and whether it may hold
// spill dirs. Both the lexical path and the resolved path must be free of .tillr and
// .pool-lanes segments, so a symlink cannot route spill dirs into a protected directory.
func usableSpillRoot(dir string) (string, bool) {
	if dir == "" {
		return "", false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	resolved, err := resolveExisting(abs)
	if err != nil {
		return "", false
	}
	if protectedPath(abs) || protectedPath(resolved) {
		return "", false
	}
	return resolved, true
}

// protectedPath reports whether any segment of p is a .tillr or .pool-lanes directory.
func protectedPath(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".tillr" || seg == ".pool-lanes" {
			return true
		}
	}
	return false
}

// resolveExisting resolves symlinks in the longest existing prefix of abs and re-appends the
// components that do not exist yet. A dangling symlink is an error.
func resolveExisting(abs string) (string, error) {
	cur := abs
	var rest []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
	real, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return "", err
	}
	return filepath.Join(append([]string{real}, rest...)...), nil
}

// ensureWritable creates dir and proves an unprivileged write into it succeeds.
func ensureWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

// existingAncestor returns dir or its nearest existing ancestor, so free space can be read
// before the spill root has been created.
func existingAncestor(dir string) string {
	for {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

var spillSeq atomic.Uint64

// CheckRoom returns an error wrapping ErrNoRoom when /tmp is below MinFreeBytes and the
// spill root that Spill would use is below it too (or no spill root resolves). The parent
// argument does not affect placement. It returns nil when /tmp has room or when the free space
// of either filesystem cannot be read.
func CheckRoom(parent string) error {
	free, err := FreeSpaceFn(sysTmp)
	if err != nil || free >= MinFreeBytes() {
		return nil
	}
	root, err := ResolveSpillDir()
	if err != nil {
		return fmt.Errorf("%w: %s has %d bytes free and no spill root: %v", ErrNoRoom, sysTmp, free, err)
	}
	spillFree, err := FreeSpaceFn(existingAncestor(root))
	if err != nil || spillFree >= MinFreeBytes() {
		return nil
	}
	return fmt.Errorf("%w: %s has %d bytes free and %s has %d; %d needed", ErrNoRoom, sysTmp, free, root, spillFree, MinFreeBytes())
}

// Spill creates a per-run temp dir under ResolveSpillDir when /tmp has less free space than
// MinFreeBytes. Otherwise it returns an empty dir and a no-op cleanup. The cleanup removes the
// spill dir only. The parent argument is accepted for call-site stability and never decides
// placement: spill dirs never land under parent's .tillr or .pool-lanes.
func Spill(parent string) (string, func(), error) {
	_ = parent
	noop := func() {}
	free, err := FreeSpaceFn(sysTmp)
	if err != nil || free >= MinFreeBytes() {
		return "", noop, nil
	}
	root, err := ResolveSpillDir()
	if err != nil {
		return "", noop, err
	}
	dir := filepath.Join(root, fmt.Sprintf("spill-%d-%d", os.Getpid(), spillSeq.Add(1)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", noop, fmt.Errorf("creating spill temp dir %s: %w", dir, err)
	}
	return dir, func() {
		_ = os.RemoveAll(dir)
	}, nil
}

// Env returns env with GOTMPDIR set to dir, and TMPDIR too when dir is short enough for a
// Unix socket path. Earlier values of those keys are replaced.
func Env(env []string, dir string) []string {
	env = withoutKey(env, "GOTMPDIR")
	env = append(env, "GOTMPDIR="+dir)
	if len(dir) <= maxTMPDIRBytes {
		env = append(withoutKey(env, "TMPDIR"), "TMPDIR="+dir)
	}
	return env
}

func withoutKey(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return out
}
