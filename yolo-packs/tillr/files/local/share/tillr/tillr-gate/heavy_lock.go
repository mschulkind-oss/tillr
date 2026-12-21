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

const (
	heavyCheckHeldEnv      = "TILLR_HEAVY_CHECK_SLOT_HELD"
	heavyCheckAdoptEnv     = "TILLR_HEAVY_CHECK_SLOT_ADOPT"
	heavyCheckSlotLimitEnv = "TILLR_HEAVY_CHECK_SLOT_LIMIT"
	defaultHeavyCheckSlots = 4
	maxHeavyCheckSlots     = 64
)

// acquireHeavyCheckSlot bounds the test-heavy entry points that otherwise compete without one
// repository-scoped cooperative cap: offer-check, change-gate (checks --fast-tree), and heavy
// proof (checks --heavy-tree). Each process holds one flock slot; the kernel releases it on exit.
// A nested child of a holder is refused rather than waiting on its parent and deadlocking.
func acquireHeavyCheckSlot(root string) (func(), error) {
	noop := func() {}
	common, err := exec.Command("git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return noop, nil
	}
	dir := filepath.Join(strings.TrimSpace(string(common)), "tillr-gate", "heavy-check-slots")
	if held := os.Getenv(heavyCheckHeldEnv); held != "" {
		heldDir, heldPID, _ := strings.Cut(held, "|")
		if heldDir == dir && heldPID != strconv.Itoa(os.Getpid()) {
			if os.Getenv(heavyCheckAdoptEnv) == "1" {
				return noop, nil
			}
			return noop, fmt.Errorf("nested heavy check inside heavy-check holder pid %s refused: waiting on its parent would deadlock", heldPID)
		}
	}
	limit := defaultHeavyCheckSlots
	if raw := strings.TrimSpace(os.Getenv(heavyCheckSlotLimitEnv)); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > maxHeavyCheckSlots {
			return noop, fmt.Errorf("%s=%q: want an integer from 1 to %d", heavyCheckSlotLimitEnv, raw, maxHeavyCheckSlots)
		}
		limit = parsed
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return noop, fmt.Errorf("heavy-check slot: %w", err)
	}
	const maxDelay = 500 * time.Millisecond
	delay := 20 * time.Millisecond
	for {
		for slot := 0; slot < limit; slot++ {
			lockPath := filepath.Join(dir, fmt.Sprintf("slot-%d.lock", slot))
			f, openErr := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
			if openErr != nil {
				return noop, fmt.Errorf("heavy-check slot %s: %w", lockPath, openErr)
			}
			err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if err == nil {
				prior := os.Getenv(heavyCheckHeldEnv)
				_ = os.Setenv(heavyCheckHeldEnv, dir+"|"+strconv.Itoa(os.Getpid()))
				return func() {
					if prior == "" {
						_ = os.Unsetenv(heavyCheckHeldEnv)
					} else {
						_ = os.Setenv(heavyCheckHeldEnv, prior)
					}
					_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
					_ = f.Close()
				}, nil
			}
			_ = f.Close()
			if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN && err != syscall.EINTR {
				return noop, fmt.Errorf("heavy-check slot %s: %w", lockPath, err)
			}
		}
		time.Sleep(delay)
		if delay < maxDelay {
			delay *= 2
		}
	}
}

// acquireHeavyTreeLock remains an alias for tests and older in-package callers; heavy-tree runs
// must share the same bounded slots as offer-check and change-gate.
func acquireHeavyTreeLock(root string) (func(), error) {
	return acquireHeavyCheckSlot(root)
}
