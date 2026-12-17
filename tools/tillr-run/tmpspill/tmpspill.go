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
	spillParentDir = ".tillr/tmp"
)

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

// RunRoot is the directory per-run tmp dirs are created in: RootEnv when set, else /tmp.
func RunRoot() string {
	if v := os.Getenv(RootEnv); v != "" {
		return v
	}
	return sysTmp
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

var spillSeq atomic.Uint64

// CheckRoom returns an error wrapping ErrNoRoom when /tmp is below MinFreeBytes and the
// filesystem holding parent, where Spill would place temp dirs, is below it too. It returns nil
// when /tmp has room or when the free space of either filesystem cannot be read.
func CheckRoom(parent string) error {
	free, err := FreeSpaceFn(sysTmp)
	if err != nil || free >= MinFreeBytes() {
		return nil
	}
	spillFree, err := FreeSpaceFn(parent)
	if err != nil || spillFree >= MinFreeBytes() {
		return nil
	}
	return fmt.Errorf("%w: %s has %d bytes free and %s has %d; %d needed", ErrNoRoom, sysTmp, free, parent, spillFree, MinFreeBytes())
}

// Spill creates a per-run temp dir under parent/.tillr/tmp when /tmp has less free space than
// MinFreeBytes. Otherwise it returns an empty dir and a no-op cleanup. The cleanup removes the
// spill dir, and the .tillr/tmp and .tillr directories above it when they are empty.
func Spill(parent string) (string, func(), error) {
	noop := func() {}
	free, err := FreeSpaceFn(sysTmp)
	if err != nil || free >= MinFreeBytes() {
		return "", noop, nil
	}
	tmpParent := filepath.Join(parent, spillParentDir)
	dir := filepath.Join(tmpParent, fmt.Sprintf("spill-%d-%d", os.Getpid(), spillSeq.Add(1)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", noop, fmt.Errorf("creating spill temp dir %s: %w", dir, err)
	}
	return dir, func() {
		_ = os.RemoveAll(dir)
		_ = os.Remove(tmpParent)
		_ = os.Remove(filepath.Dir(tmpParent))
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
