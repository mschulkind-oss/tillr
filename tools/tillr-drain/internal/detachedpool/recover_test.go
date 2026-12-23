package detachedpool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func recoverGetenv(tier1 string) func(string) string {
	return func(key string) string {
		switch key {
		case EphemeralDirEnv:
			return tier1
		case Tier1MinFreeBytesEnv, Tier1MinFreePctEnv:
			return "1"
		}
		return ""
	}
}

func recoverTestOpts(repo, legacy string, getenv func(string) string) RecoverOptions {
	return RecoverOptions{
		RepoRoot:          repo,
		Getenv:            getenv,
		LegacyTmpDir:      legacy,
		HoldersOfWorktree: func(...string) ([]int, error) { return nil, nil },
	}
}

// crashPool simulates the owning process dying: the kernel drops every owner
// flock while the slots and their leases stay on disk.
func crashPool(p *Pool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for dir, f := range p.slotLocks {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		delete(p.slotLocks, dir)
	}
}

func gitListed(t *testing.T, repo string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").CombinedOutput()
	if err != nil {
		t.Fatalf("worktree list: %v\n%s", err, out)
	}
	return string(out)
}

func reasonsOf(entries []SlotRecoveryEntry) map[string]string {
	m := map[string]string{}
	for _, e := range entries {
		m[e.Path] = e.Reason
	}
	return m
}

func mustRecover(t *testing.T, opts RecoverOptions) RecoveryReport {
	t.Helper()
	rep, err := RecoverAbandoned(context.Background(), opts)
	if err != nil {
		t.Fatalf("RecoverAbandoned: %v", err)
	}
	return rep
}

func TestRecoverReclaimsCrashedCleanSlotWithoutNewAllocation(t *testing.T) {
	repo, rev1, _ := initTestRepo(t)
	tier1 := t.TempDir()
	legacy := t.TempDir()
	getenv := recoverGetenv(tier1)
	pool := New(Config{RepoRoot: repo, Getenv: getenv})
	dir, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	crashPool(pool)

	created := pool.CreatedCount()
	rep := mustRecover(t, recoverTestOpts(repo, legacy, getenv))
	if len(rep.Reclaimed) != 1 || rep.Reclaimed[0].Path != dir {
		t.Fatalf("want exactly %s reclaimed, got reclaimed=%+v retained=%+v", dir, rep.Reclaimed, rep.Retained)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("slot dir survived: %v", err)
	}
	if _, err := os.Stat(ownerLockPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("owner lease survived: %v", err)
	}
	if strings.Contains(gitListed(t, repo), dir) {
		t.Fatalf("git registration survived for %s", dir)
	}
	if pool.CreatedCount() != created {
		t.Fatal("recovery must not allocate")
	}
	again := mustRecover(t, recoverTestOpts(repo, legacy, getenv))
	if len(again.Reclaimed) != 0 {
		t.Fatalf("second pass reclaimed %+v", again.Reclaimed)
	}
}

func TestRecoverKeepsLiveActiveAndIdleSlotsOwnedByAnotherPool(t *testing.T) {
	repo, rev1, _ := initTestRepo(t)
	tier1 := t.TempDir()
	legacy := t.TempDir()
	getenv := recoverGetenv(tier1)
	pool := New(Config{RepoRoot: repo, Getenv: getenv})
	idleDir, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	activeDir, _, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	// No open FDs or processes inside either checkout: only the pool's flock protects them.
	rep := mustRecover(t, recoverTestOpts(repo, legacy, getenv))
	got := reasonsOf(rep.Retained)
	if got[idleDir] != ReasonLivePoolOwner || got[activeDir] != ReasonLivePoolOwner {
		t.Fatalf("want live-pool-owner for idle and active, got %v (reclaimed %+v)", got, rep.Reclaimed)
	}
	for _, dir := range []string{idleDir, activeDir} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("live slot removed: %v", err)
		}
	}
}

func TestRecoverReclaimsLegacyRootAfterConfigurationMoves(t *testing.T) {
	repo, rev1, _ := initTestRepo(t)
	legacy := t.TempDir()
	legacyTier1 := filepath.Join(legacy, "tillr-ephemeral")
	oldGetenv := recoverGetenv(legacyTier1)
	pool := New(Config{RepoRoot: repo, Getenv: oldGetenv})
	dir, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	crashPool(pool)

	newGetenv := recoverGetenv(t.TempDir())
	rep := mustRecover(t, recoverTestOpts(repo, legacy, newGetenv))
	if len(rep.Reclaimed) != 1 || rep.Reclaimed[0].Path != dir {
		t.Fatalf("legacy slot %s not reclaimed: %+v", dir, rep)
	}
}

func TestRecoverRetainsUnleasedDirtyAndLockedSlots(t *testing.T) {
	repo, rev1, _ := initTestRepo(t)
	tier1 := t.TempDir()
	legacy := t.TempDir()
	getenv := recoverGetenv(tier1)
	pool := New(Config{RepoRoot: repo, Getenv: getenv})
	root := filepath.Join(tier1, repoScope(repo), "detached")

	// Unleased: a registered clean worktree with no owner lease.
	unleased := filepath.Join(root, "slot-unleased")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "--detach", "--force", unleased, rev1).CombinedOutput(); err != nil {
		t.Fatalf("worktree add: %v\n%s", err, out)
	}
	// Dirty: crashed slot with a modified tracked file.
	// Acquire both before releasing either so warm reuse cannot alias them.
	dirtyDir, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	lockedDir, release2, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirtyDir, "file.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	release()
	// Locked: crashed clean slot with an intentional git lock.
	release2()
	if out, err := exec.Command("git", "-C", repo, "worktree", "lock", lockedDir).CombinedOutput(); err != nil {
		t.Fatalf("worktree lock: %v\n%s", err, out)
	}
	crashPool(pool)

	rep := mustRecover(t, recoverTestOpts(repo, legacy, getenv))
	got := reasonsOf(rep.Retained)
	if got[unleased] != ReasonMissingOwnerLock {
		t.Fatalf("unleased: want %s, got %v", ReasonMissingOwnerLock, got)
	}
	if got[dirtyDir] != ReasonDirtyWorktree {
		t.Fatalf("dirty: want %s, got %v", ReasonDirtyWorktree, got)
	}
	if got[lockedDir] != ReasonLockedWorktree {
		t.Fatalf("locked: want %s, got %v", ReasonLockedWorktree, got)
	}
	if len(rep.Reclaimed) != 0 {
		t.Fatalf("nothing should be reclaimed, got %+v", rep.Reclaimed)
	}
}

func TestRecoverFailsClosedOnOwnershipInspectionFailure(t *testing.T) {
	repo, rev1, _ := initTestRepo(t)
	tier1 := t.TempDir()
	legacy := t.TempDir()
	getenv := recoverGetenv(tier1)
	pool := New(Config{RepoRoot: repo, Getenv: getenv})
	dir, release, err := pool.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	release()
	crashPool(pool)

	failing := recoverTestOpts(repo, legacy, getenv)
	failing.HoldersOfWorktree = func(...string) ([]int, error) { return nil, errors.New("proc unreadable") }
	rep := mustRecover(t, failing)
	if reasonsOf(rep.Retained)[dir] != ReasonInspectionFailed || len(rep.Reclaimed) != 0 {
		t.Fatalf("holder error must retain: %+v", rep)
	}
	nilInspector := recoverTestOpts(repo, legacy, getenv)
	nilInspector.HoldersOfWorktree = nil
	rep = mustRecover(t, nilInspector)
	if reasonsOf(rep.Retained)[dir] != ReasonInspectionFailed || len(rep.Reclaimed) != 0 {
		t.Fatalf("nil inspector must retain: %+v", rep)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("slot removed despite inspection failure: %v", err)
	}
	rep = mustRecover(t, recoverTestOpts(repo, legacy, getenv))
	if len(rep.Reclaimed) != 1 {
		t.Fatalf("slot should be reclaimable once inspection succeeds: %+v", rep)
	}
}

func TestRecoverIsolatesRepositories(t *testing.T) {
	repoA, rev1, _ := initTestRepo(t)
	repoB, revB, _ := initTestRepo(t)
	tier1 := t.TempDir()
	legacy := t.TempDir()
	getenv := recoverGetenv(tier1)

	poolB := New(Config{RepoRoot: repoB, Getenv: getenv})
	dirB, releaseB, err := poolB.Acquire(context.Background(), revB)
	if err != nil {
		t.Fatal(err)
	}
	releaseB()
	crashPool(poolB)

	poolA := New(Config{RepoRoot: repoA, Getenv: getenv})
	_, releaseA, err := poolA.Acquire(context.Background(), rev1)
	if err != nil {
		t.Fatal(err)
	}
	releaseA()
	crashPool(poolA)

	// A foreign repository's linked worktree placed inside repo A's root with an unlocked lease.
	rootA := filepath.Join(tier1, repoScope(repoA), "detached")
	foreign := filepath.Join(rootA, "slot-foreign")
	if out, err := exec.Command("git", "-C", repoB, "worktree", "add", "--detach", "--force", foreign, revB).CombinedOutput(); err != nil {
		t.Fatalf("foreign worktree add: %v\n%s", err, out)
	}
	if err := os.WriteFile(ownerLockPath(foreign), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	rep := mustRecover(t, recoverTestOpts(repoA, legacy, getenv))
	if reasonsOf(rep.Retained)[foreign] != ReasonNonOwnedRegistration {
		t.Fatalf("foreign registration must be retained as non-owned: %+v", rep)
	}
	if _, err := os.Stat(dirB); err != nil {
		t.Fatalf("other repository's slot touched: %v", err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("foreign worktree removed: %v", err)
	}
}

func TestRecoverBoundedPerPassAndIdempotent(t *testing.T) {
	repo, rev1, _ := initTestRepo(t)
	tier1 := t.TempDir()
	legacy := t.TempDir()
	getenv := recoverGetenv(tier1)
	pool := New(Config{RepoRoot: repo, Getenv: getenv})
	var dirs []string
	for i := 0; i < 3; i++ {
		dir, _, err := pool.Acquire(context.Background(), rev1)
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	for _, dir := range dirs {
		pool.releaseSlotLockKeepDir(dir)
	}
	crashPool(pool)

	opts := recoverTestOpts(repo, legacy, getenv)
	opts.MaxPerPass = 1
	rep := mustRecover(t, opts)
	if len(rep.Reclaimed) != 1 || rep.DeferredCount != 2 {
		t.Fatalf("pass 1: want 1 reclaimed and 2 deferred, got %d/%d", len(rep.Reclaimed), rep.DeferredCount)
	}
	total := len(rep.Reclaimed)
	for i := 0; i < 5; i++ {
		rep = mustRecover(t, opts)
		total += len(rep.Reclaimed)
	}
	if total != 3 {
		t.Fatalf("want all 3 reclaimed across passes, got %d", total)
	}
	if rep = mustRecover(t, opts); len(rep.Reclaimed) != 0 || rep.DeferredCount != 0 {
		t.Fatalf("drained pass must be a no-op: %+v", rep)
	}
}

// releaseSlotLockKeepDir is a test helper: it leaves the slot in place as an
// idle entry without dropping its lease, as a pool does on release.
func (p *Pool) releaseSlotLockKeepDir(dir string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.inUse, dir)
	p.idle = append(p.idle, dir)
}
