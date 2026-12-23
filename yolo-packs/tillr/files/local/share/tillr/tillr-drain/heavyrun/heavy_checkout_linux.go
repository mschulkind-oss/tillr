//go:build linux

package heavyrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// heavyProcRoot is the process table a cleanup guard inspects. Tests point it at a
// fake table to make top-level enumeration or per-process channels fail deterministically.
var heavyProcRoot = "/proc"

// checkoutHolders returns the pids of live processes that still belong to the proof a
// cleanup guard names or still use its checkout. A process belongs to the proof when it
// is in the supervisor's process group or carries the supervisor's owner token; such a
// process retains the checkout while it lives, whatever files it holds. Any other process
// retains the checkout only when it readably uses it (working directory, root, executable,
// or an open descriptor inside it). An error enumerating the process table is returned so
// the caller fails closed.
func checkoutHolders(marker HeavyCleanupMarker) ([]int, error) {
	return checkoutHoldersIn(heavyProcRoot, marker)
}

func checkoutHoldersIn(procDir string, marker HeavyCleanupMarker) ([]int, error) {
	checkout := marker.Checkout
	roots := []string{filepath.Clean(checkout)}
	if real, err := filepath.EvalSymlinks(checkout); err == nil && real != roots[0] {
		roots = append(roots, real)
	}
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return nil, err
	}
	self := os.Getpid()
	token := HeavyCleanupOwnerEnv + "=" + cleanupOwnerToken(marker)
	var holders []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		base := filepath.Join(procDir, e.Name())
		state, pgrp, statErr := procStat(base)
		if errors.Is(statErr, os.ErrNotExist) && !pidDirPresent(base) {
			continue // the process exited during the scan and its directory is gone
		}
		// A still-visible directory with a missing stat file is not a vanished process: its
		// other channels are evaluated below, so positive attribution is never masked.
		if statErr == nil && (state == "Z" || state == "X") {
			continue // exited; its descriptors and mappings are already closed
		}
		// Every readable channel is evaluated, so an unreadable stat or link cannot hide
		// positive attribution on another channel. A process with no positive attribution
		// is unrelated, whatever it failed to show.
		if statErr == nil && pgrp == marker.PID {
			holders = append(holders, pid)
			continue
		}
		if environHasEntry(base, token) || pidUsesCheckout(base, roots) {
			holders = append(holders, pid)
		}
	}
	return holders, nil
}

// pidDirPresent reports whether the /proc/<pid> directory itself is still visible. Only a
// vanished directory proves the process exited; a missing stat file alone does not.
func pidDirPresent(base string) bool {
	_, err := os.Stat(base)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

// procStat returns the scheduler state and process group from /proc/<pid>/stat. The
// command name may contain spaces or parentheses; the fields follow the last ')'.
func procStat(base string) (string, int, error) {
	raw, err := os.ReadFile(filepath.Join(base, "stat"))
	if err != nil {
		return "", 0, err
	}
	s := string(raw)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return "", 0, fmt.Errorf("malformed stat")
	}
	fields := strings.Fields(s[i+1:])
	if len(fields) < 3 {
		return "", 0, fmt.Errorf("malformed stat")
	}
	pgrp, err := strconv.Atoi(fields[2])
	if err != nil {
		return "", 0, fmt.Errorf("malformed process group: %w", err)
	}
	return fields[0], pgrp, nil
}

// environHasEntry reports whether the process environment holds the exact NAME=value entry.
// An unreadable environment reports false: the entry cannot be seen.
func environHasEntry(base, entry string) bool {
	raw, err := os.ReadFile(filepath.Join(base, "environ"))
	if err != nil {
		return false
	}
	for _, kv := range strings.Split(string(raw), "\x00") {
		if kv == entry {
			return true
		}
	}
	return false
}

// pidUsesCheckout reports whether any readable cwd, root, exe, or open descriptor of the
// process resolves inside roots. An unreadable link is skipped, and the remaining links
// are still evaluated: failing to read one channel is never evidence against another.
func pidUsesCheckout(base string, roots []string) bool {
	for _, name := range []string{"cwd", "root", "exe"} {
		if target, err := os.Readlink(filepath.Join(base, name)); err == nil && within(target, roots) {
			return true
		}
	}
	// A partially readable descriptor table still yields the entries it did list.
	fds, _ := os.ReadDir(filepath.Join(base, "fd"))
	for _, fd := range fds {
		if target, err := os.Readlink(filepath.Join(base, "fd", fd.Name())); err == nil && within(target, roots) {
			return true
		}
	}
	return false
}
