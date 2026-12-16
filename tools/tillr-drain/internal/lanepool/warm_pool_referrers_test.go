package lanepool

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

// referrerWaitLimit bounds only the failure path of the unlocked-walk tests;
// a passing run never waits on it.
const referrerWaitLimit = 5 * time.Minute

func TestSlotReferrersRunsWithoutWarmPoolLock(t *testing.T) {
	t.Parallel()
	repo, _ := initTestRepo(t)
	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: t.TempDir(),
		MaxSlots: 2,
		Getenv:   func(string) string { return "" },
	})

	pool.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = pool.slotReferrers()
	}()
	select {
	case <-done:
	case <-time.After(referrerWaitLimit):
		pool.mu.Unlock()
		t.Fatal("slotReferrers blocked on the WarmPool lock")
	}
	pool.mu.Unlock()
}

func TestLockWithReferrersReturnsLockedAndCurrentLinks(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()
	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 2,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	slot0, release, err := pool.Acquire(context.Background(), "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer release()
	linkA := filepath.Join(laneRoot, "item-a", "worktree")
	if err := os.MkdirAll(filepath.Dir(linkA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, linkA); err != nil {
		t.Fatal(err)
	}

	referrers, scanOK := pool.lockWithReferrers()
	if pool.mu.TryLock() {
		pool.mu.Unlock()
		t.Fatal("lockWithReferrers returned without holding WarmPool lock")
	}
	pool.mu.Unlock()
	if !scanOK || !slices.Equal(referrers[slot0], []string{filepath.Join(canonicalSlotPath(filepath.Dir(linkA)), "worktree")}) {
		t.Fatalf("referrers[%s] = %v (scanOK=%v), want the item-a worktree link", slot0, referrers[slot0], scanOK)
	}

	if err := os.Remove(linkA); err != nil {
		t.Fatal(err)
	}
	referrers, scanOK = pool.lockWithReferrers()
	pool.mu.Unlock()
	if !scanOK || len(referrers[slot0]) != 0 {
		t.Fatalf("after removing link, referrers[%s] = %v (scanOK=%v), want none", slot0, referrers[slot0], scanOK)
	}
}

// TestLockWithReferrersStableUnderConcurrentLeaseChurn drives epoch changes
// while the walk runs and asserts a live out-of-band link is never dropped.
func TestLockWithReferrersStableUnderConcurrentLeaseChurn(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()
	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 4,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	slot0, release, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer release()
	linkA := filepath.Join(laneRoot, "item-a", "worktree")
	if err := os.MkdirAll(filepath.Dir(linkA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, linkA); err != nil {
		t.Fatal(err)
	}
	wantLink := filepath.Join(canonicalSlotPath(filepath.Dir(linkA)), "worktree")

	stop := make(chan struct{})
	var churn sync.WaitGroup
	churn.Add(1)
	go func() {
		defer churn.Done()
		for {
			select {
			case <-stop:
				return
			default:
				pool.NoteLinked(slot0)
			}
		}
	}()
	defer func() {
		close(stop)
		churn.Wait()
	}()

	for i := 0; i < 50; i++ {
		referrers, scanOK := pool.lockWithReferrers()
		pool.mu.Unlock()
		if !scanOK || !slices.Contains(referrers[slot0], wantLink) {
			t.Fatalf("iteration %d: referrers[%s] = %v (scanOK=%v), want %s", i, slot0, referrers[slot0], scanOK, wantLink)
		}
	}
}

// TestReclaimOrphanedKeepsSlotWithOutOfBandLinkUnderConcurrentReclaim
// races ReclaimOrphaned against a concurrent Acquire of another slot.
func TestReclaimOrphanedKeepsSlotWithOutOfBandLinkUnderConcurrentReclaim(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()
	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 4,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	slot0, release, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer release()
	linkA := filepath.Join(laneRoot, "item-a", "worktree")
	if err := os.MkdirAll(filepath.Dir(linkA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, linkA); err != nil {
		t.Fatal(err)
	}
	pool.NoteLinked(slot0)

	var acquirer sync.WaitGroup
	acquirer.Add(1)
	go func() {
		defer acquirer.Done()
		_, releaseB, err := pool.Acquire(ctx, "tillr/test/item-b", commit1)
		if err == nil {
			releaseB()
		}
	}()
	for i := 0; i < 20; i++ {
		pool.ReclaimOrphaned()
		if !pool.IsLeased(slot0) {
			t.Fatalf("iteration %d: slot0 with live out-of-band link was reclaimed", i)
		}
	}
	acquirer.Wait()
	if !pool.IsLeased(slot0) {
		t.Fatal("slot0 with live out-of-band link is not leased after concurrent acquire")
	}
}

// TestLockWithReferrersTerminatesUnderSustainedEpochChurn keeps NoteLinked
// advancing epoch for the whole test so every unlocked walk is invalidated, and
// asserts lockWithReferrers still returns: the bounded final walk runs under p.mu.
func TestLockWithReferrersTerminatesUnderSustainedEpochChurn(t *testing.T) {
	t.Parallel()
	repo, _ := initTestRepo(t)
	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: t.TempDir(),
		MaxSlots: 2,
		Getenv:   func(string) string { return "" },
	})

	stop := make(chan struct{})
	slotPath := filepath.Join(t.TempDir(), "slot-0")
	var churn sync.WaitGroup
	churn.Add(1)
	go func() {
		defer churn.Done()
		for {
			select {
			case <-stop:
				return
			default:
				pool.NoteLinked(slotPath)
			}
		}
	}()
	defer func() {
		close(stop)
		churn.Wait()
	}()

	for i := 0; i < 50; i++ {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = pool.lockWithReferrers()
			pool.mu.Unlock()
		}()
		select {
		case <-done:
		case <-time.After(referrerWaitLimit):
			t.Fatalf("iteration %d: lockWithReferrers did not terminate under epoch churn", i)
		}
	}
}

// TestReleaseRacingDestroyIdleAndClaimNeverRepinsSlot races Release against
// DestroyIdle and a claimant on a single-slot pool. Once every goroutine has
// finished, no slot may remain pinned in inUse or linked, because nothing holds
// it and no lane symlink references it.
func TestReleaseRacingDestroyIdleAndClaimNeverRepinsSlot(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()
	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot: repo,
		LaneRoot: laneRoot,
		MaxSlots: 1,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	for i := 0; i < 50; i++ {
		slot, release, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
		if err != nil {
			t.Fatalf("iteration %d: Acquire: %v", i, err)
		}
		link := filepath.Join(laneRoot, "item-a", "worktree")
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatalf("iteration %d: MkdirAll: %v", i, err)
		}
		if err := os.Symlink(slot, link); err != nil {
			t.Fatalf("iteration %d: Symlink: %v", i, err)
		}
		pool.NoteLinked(slot)
		var racers sync.WaitGroup
		racers.Add(3)
		go func() {
			defer racers.Done()
			_ = os.Remove(link)
			release()
		}()
		go func() {
			defer racers.Done()
			pool.DestroyIdle(ctx)
		}()
		go func() {
			defer racers.Done()
			_, releaseB, err := pool.Acquire(ctx, "tillr/test/item-b", commit1)
			if err == nil {
				releaseB()
			}
		}()
		racers.Wait()

		pool.mu.Lock()
		pinned := len(pool.inUse)
		linked := len(pool.linked)
		pool.mu.Unlock()
		if pinned != 0 || linked != 0 {
			t.Fatalf("iteration %d: after all releases, inUse=%d linked=%d; want 0 0", i, pinned, linked)
		}
	}
}

func TestWarmPoolTrackedReferrersAvoidsRepeatedWalksAndSkipsDotDirs(t *testing.T) {
	t.Parallel()
	repo, commit1 := initTestRepo(t)
	laneRoot := t.TempDir()
	tier2 := t.TempDir()

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	pool := NewWarmPool(WarmPoolConfig{
		RepoRoot:        repo,
		LaneRoot:        laneRoot,
		Tier2Dir:        tier2,
		MaxSlots:        2,
		ReclaimInterval: time.Second,
	})
	pool.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	defer pool.DestroyIdle(context.Background())

	ctx := context.Background()
	slot0, _, err := pool.Acquire(ctx, "tillr/test/item-a", commit1)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	link := filepath.Join(laneRoot, "item-a", "worktree")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, link); err != nil {
		t.Fatal(err)
	}
	pool.NoteLinked(slot0)

	// Dot-directories (other than .order-record) must be skipped by slotReferrers;
	// point .dot-ignored/worktree at slot0 so any walk into it would show up in refs[slot0].
	dotLink := filepath.Join(laneRoot, ".dot-ignored", "worktree")
	if err := os.MkdirAll(filepath.Dir(dotLink), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, dotLink); err != nil {
		t.Fatal(err)
	}

	walksBefore := pool.WalkCount()
	refs := pool.HeldSlotReferrers()
	if len(refs[slot0]) != 1 || refs[slot0][0] != link {
		t.Fatalf("HeldSlotReferrers[%s] = %v, want [%s]", slot0, refs[slot0], link)
	}
	if got := pool.WalkCount(); got != walksBefore+1 {
		t.Fatalf("initial WalkCount = %d, want %d", got, walksBefore+1)
	}

	// Repeated ReclaimOrphaned / HeldSlotReferrers within reconcileInterval must not re-walk.
	for i := 0; i < 5; i++ {
		nowMu.Lock()
		now = now.Add(time.Second)
		nowMu.Unlock()
		if n := pool.ReclaimOrphaned(); n != 0 {
			t.Fatalf("tick %d: ReclaimOrphaned = %d, want 0", i, n)
		}
		refs = pool.HeldSlotReferrers()
		if len(refs[slot0]) != 1 {
			t.Fatalf("tick %d: HeldSlotReferrers[%s] = %v, want 1", i, slot0, refs[slot0])
		}
	}
	if got := pool.WalkCount(); got != walksBefore+1 {
		t.Fatalf("WalkCount after 5 ticks within reconcileInterval = %d, want %d", got, walksBefore+1)
	}

	// Removing the tracked symlink must be detected immediately on the next tick without a walk.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if n := pool.ReclaimOrphaned(); n != 1 {
		t.Fatalf("ReclaimOrphaned after unlink = %d, want 1", n)
	}
	if got := pool.WalkCount(); got != walksBefore+1 {
		t.Fatalf("WalkCount after tracked unlink reclaim = %d, want %d", got, walksBefore+1)
	}

	// Advancing past reconcileInterval triggers bounded periodic reconciliation.
	nowMu.Lock()
	now = now.Add(pool.reconcileInterval() + time.Second)
	nowMu.Unlock()
	pool.ReclaimOrphaned()
	if got := pool.WalkCount(); got != walksBefore+2 {
		t.Fatalf("WalkCount after reconcileInterval = %d, want %d", got, walksBefore+2)
	}
}
