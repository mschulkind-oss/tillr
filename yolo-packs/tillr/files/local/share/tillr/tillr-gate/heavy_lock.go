package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// heavyTreeHeldEnv marks a process tree that already holds a heavy-tree gate lock. Its value is
// "<lock path>|<holder pid>". A heavy-tree run spawns go-test checks whose own tests may invoke
// `checks --heavy-tree` on a repository; a child inherits the marker and must not wait on its
// parent's lock for that same repository, which would deadlock. A marker naming another
// repository's lock is ignored, so unrelated repositories are never refused.
const heavyTreeHeldEnv = "TILLR_HEAVY_TREE_LOCK_HELD"

// acquireHeavyTreeLock serializes `checks --heavy-tree` runs (concurrency cap 1)
// across every caller that shares one git common directory: trunk proof, loop
// revision checks, and step examination. The lock is an flock, released by the
// kernel when the holder exits, so a killed run never strands it.
// A child of the holder (marker names this lock and another PID) is refused rather than let through: it
// would be a second heavy-tree run beside its parent, and waiting on the parent would deadlock.
// It returns a no-op release when root is not inside a git repository (nothing to share a cap across).
func acquireHeavyTreeLock(root string) (func(), error) {
	noop := func() {}
	common, err := exec.Command("git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return noop, nil
	}
	dir := filepath.Join(strings.TrimSpace(string(common)), "tillr-gate")
	lockPath := filepath.Join(dir, "heavy-tree.lock")
	if held := os.Getenv(heavyTreeHeldEnv); held != "" {
		heldLock, heldPID, _ := strings.Cut(held, "|")
		if heldLock == lockPath && heldPID != strconv.Itoa(os.Getpid()) {
			return noop, fmt.Errorf("nested heavy-tree run inside heavy-tree holder pid %s refused: it would run a second heavy-tree run concurrently", heldPID)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return noop, fmt.Errorf("heavy-tree lock: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return noop, fmt.Errorf("heavy-tree lock: %w", err)
	}
	const maxDelay = 500 * time.Millisecond
	delay := 20 * time.Millisecond
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN && err != syscall.EINTR {
			_ = f.Close()
			return noop, fmt.Errorf("heavy-tree lock: %w", err)
		}
		time.Sleep(delay)
		if delay < maxDelay {
			delay *= 2
		}
	}
	_ = os.Setenv(heavyTreeHeldEnv, lockPath+"|"+strconv.Itoa(os.Getpid()))
	release := func() {
		_ = os.Unsetenv(heavyTreeHeldEnv)
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	return release, nil
}
