package boundary

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// InitializingLockReason is the reason `git worktree add` writes into a registration's
// `locked` file while it checks the new worktree out, and removes once the checkout is done.
// A registration still carrying it was left by an add that never finished.
const InitializingLockReason = "initializing"

// ProcRoot is the process table HoldersOfWorktree reads. Tests point it elsewhere.
var ProcRoot = "/proc"

// ReleaseAbandonedRegistration runs under the worktree registry lock, before a caller removes
// a worktree directory or replaces its registration. Git refuses to remove or prune a locked
// registration, so a lock left behind keeps the branch claimed by a directory that may no
// longer exist, and every later `git worktree add -B` of that branch fails.
//
// It answers nil when work has no locked registration, or when the lock is the one an
// interrupted `git worktree add` leaves (`initializing`) and no live process names the
// worktree: that lock is unlocked, so the caller's remove and prune clear the registration.
// It refuses — and the caller must then leave both the directory and the registration
// alone — when a live process holds the worktree, when the lock carries any other reason
// (someone locked it on purpose), or when the process table cannot be read.
func ReleaseAbandonedRegistration(ctx context.Context, repo, work string) error {
	reg, found, err := findLockedRegistration(ctx, repo, "", work)
	if err != nil || !found {
		return err
	}
	reason, err := os.ReadFile(filepath.Join(reg.admin, "locked"))
	if os.IsNotExist(err) {
		return nil // The add finished between the scan and this read.
	}
	if err != nil {
		return err
	}
	why := strings.TrimSpace(string(reason))
	if why != InitializingLockReason {
		return drainmodel.Externalf("the worktree %s is locked (%q); unlock it (git worktree unlock %s) before it can be removed", reg.worktree, why, reg.worktree)
	}
	holders, err := HoldersOfWorktree(reg.worktree, work)
	if err != nil {
		return drainmodel.Externalf("the worktree %s is locked %q and whether a process still holds it cannot be read: %v", reg.worktree, why, err)
	}
	if len(holders) > 0 {
		return drainmodel.Externalf("the worktree %s is locked %q by a live process (pid %s); it is left alone until that process ends", reg.worktree, why, joinPIDs(holders))
	}
	if _, err := heavy.GitOutput(ctx, repo, "worktree", "unlock", reg.worktree); err != nil {
		return err
	}
	return nil
}

// HoldersOfWorktree answers the live processes, other than this one, that hold a worktree:
// one whose working directory is inside it, whose arguments name it or a path inside it, or
// whose environment sets GIT_WORK_TREE to it. Those are the three ways a `git worktree add`
// and the checkout it runs can be seen working on the directory. Each path in paths is one
// spelling of the same worktree.
func HoldersOfWorktree(paths ...string) ([]int, error) {
	var roots []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		roots = append(roots, filepath.Clean(abs))
		if resolved, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
			roots = append(roots, filepath.Join(resolved, filepath.Base(abs)))
		}
	}
	entries, err := os.ReadDir(ProcRoot)
	if err != nil {
		return nil, err
	}
	self := os.Getpid()
	var held []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		if processHolds(filepath.Join(ProcRoot, e.Name()), roots) {
			held = append(held, pid)
		}
	}
	sort.Ints(held)
	return held, nil
}

func processHolds(dir string, roots []string) bool {
	if cwd, err := os.Readlink(filepath.Join(dir, "cwd")); err == nil {
		// Linux appends this suffix when the working directory has been unlinked.
		if underAny(strings.TrimSuffix(cwd, " (deleted)"), roots) {
			return true
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
		for _, arg := range bytes.Split(raw, []byte{0}) {
			if len(arg) > 0 && underAny(string(arg), roots) {
				return true
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "environ")); err == nil {
		for _, kv := range bytes.Split(raw, []byte{0}) {
			if v, ok := strings.CutPrefix(string(kv), "GIT_WORK_TREE="); ok && underAny(v, roots) {
				return true
			}
		}
	}
	return false
}

// underAny compares path components, not string prefixes: lane-1-other is not lane-1.
func underAny(p string, roots []string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	p = filepath.Clean(p)
	for _, root := range roots {
		rel, err := filepath.Rel(root, p)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func joinPIDs(pids []int) string {
	s := make([]string, len(pids))
	for i, pid := range pids {
		s[i] = strconv.Itoa(pid)
	}
	return strings.Join(s, ", ")
}

// lockedRegistration is one administrative directory under <common>/worktrees whose
// registration carries a `locked` file.
type lockedRegistration struct {
	admin    string
	worktree string
	lock     os.FileInfo
}

// findLockedRegistration finds work's locked registration by the administrative directory's
// backpointer rather than through the checkout, because the checkout's directory or `.git`
// file can be gone while the registration remains.
func findLockedRegistration(ctx context.Context, repo, common, work string) (lockedRegistration, bool, error) {
	if common == "" {
		resolved, err := BoundaryGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return lockedRegistration{}, false, err
		}
		common = strings.TrimSpace(resolved)
	}
	absWork, err := filepath.Abs(work)
	if err != nil {
		return lockedRegistration{}, false, err
	}
	registry := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(registry)
	if os.IsNotExist(err) {
		return lockedRegistration{}, false, nil
	}
	if err != nil {
		return lockedRegistration{}, false, err
	}
	target := filepath.Join(absWork, ".git")
	canonical := target
	if parent, err := filepath.EvalSymlinks(filepath.Dir(absWork)); err == nil {
		canonical = filepath.Join(parent, filepath.Base(absWork), ".git")
	} else if !os.IsNotExist(err) {
		return lockedRegistration{}, false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		admin := filepath.Join(registry, entry.Name())
		info, statErr := os.Stat(filepath.Join(admin, "locked"))
		if os.IsNotExist(statErr) {
			continue
		}
		backpointer, readErr := os.ReadFile(filepath.Join(admin, "gitdir"))
		if os.IsNotExist(readErr) {
			continue // An incomplete registration without a path cannot name this checkout.
		}
		if readErr != nil {
			return lockedRegistration{}, false, readErr
		}
		gitfile := strings.TrimSuffix(string(backpointer), "\n")
		if !filepath.IsAbs(gitfile) {
			gitfile = filepath.Join(admin, gitfile)
		}
		path := filepath.Clean(gitfile)
		if path != canonical && path != target {
			continue
		}
		if statErr != nil {
			return lockedRegistration{}, false, statErr
		}
		return lockedRegistration{admin: admin, worktree: filepath.Dir(path), lock: info}, true, nil
	}
	return lockedRegistration{}, false, nil
}

// ReleaseAbandonedUnder runs under the worktree registry lock. It unlocks every registration
// whose worktree lies directly under parent, is locked `initializing`, and has no live
// process holding it, and answers those worktree paths so the caller can remove their
// directories and prune. A registration that is not locked that way, or that a live add
// still holds, is left alone: a sibling replay may be running in it.
func ReleaseAbandonedUnder(ctx context.Context, repo, parent string) ([]string, error) {
	resolved, err := BoundaryGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	registry := filepath.Join(strings.TrimSpace(resolved), "worktrees")
	entries, err := os.ReadDir(registry)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	roots := []string{filepath.Clean(parent)}
	if r, err := filepath.EvalSymlinks(parent); err == nil {
		roots = append(roots, r)
	}
	var released []string
	for _, entry := range entries {
		admin := filepath.Join(registry, entry.Name())
		reason, err := os.ReadFile(filepath.Join(admin, "locked"))
		if err != nil || strings.TrimSpace(string(reason)) != InitializingLockReason {
			continue
		}
		pointer, err := os.ReadFile(filepath.Join(admin, "gitdir"))
		if err != nil {
			continue
		}
		wt := filepath.Dir(filepath.Clean(strings.TrimSuffix(string(pointer), "\n")))
		inside := false
		for _, root := range roots {
			if filepath.Dir(wt) == root {
				inside = true
			}
		}
		if !inside {
			continue
		}
		holders, err := HoldersOfWorktree(wt)
		if err != nil || len(holders) > 0 {
			continue
		}
		if _, err := heavy.GitOutput(ctx, repo, "worktree", "unlock", wt); err != nil {
			return released, err
		}
		released = append(released, wt)
	}
	return released, nil
}
