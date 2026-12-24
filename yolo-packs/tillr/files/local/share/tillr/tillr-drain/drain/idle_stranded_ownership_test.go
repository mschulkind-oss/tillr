package drain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// An ended worker that failed in the infrastructure class leaves the loop's
// infrastructure streak above zero after it has stopped. With no active run,
// no stage fault and nothing dispatchable, that leftover streak must not keep
// the loop from waiting for a trigger: a full pass would only re-plan the same
// nothing-dispatchable store on every fallback tick.
func TestEndedInfrastructureStreakKeepsIdleWait(t *testing.T) {
	f, l := passFixture(t, "held-a")
	l.cfg.ExitWhenDrained = false
	ctx := t.Context()
	now := l.cfg.Now().UTC()
	l.enablePollReader()
	defer func() {
		l.disableAndClosePollReader()
		l.closeIdleReader()
	}()
	_ = f

	l.mu.Lock()
	l.infraStreak = 1
	l.mu.Unlock()

	if l.activeCount() != 0 || l.hasStageFaults() {
		t.Fatalf("fixture has live work: active=%d stageFaults=%v", l.activeCount(), l.hasStageFaults())
	}
	snap := l.captureIdleState(ctx, nil, now)
	if snap == nil {
		t.Fatalf("captureIdleState = nil with an ended infrastructure streak of %d and nothing runnable: the loop would re-plan on every fallback tick", l.infrastructureStreak())
	}
	l.setIdleState(snap)
	if !l.idleUnchanged(ctx, now) {
		t.Fatal("idleUnchanged = false with an ended infrastructure streak and an unchanged store: the loop would re-plan on every wake")
	}
	if !l.idleFallbackUnchanged(ctx, false) {
		t.Fatal("idleFallbackUnchanged = false with an ended infrastructure streak and an unchanged store: background actors would scan on every fallback tick")
	}
}

// The combined state the consumer reported as a busy spin: an ended worker that
// failed in the infrastructure class, an item still in the queue, an examination
// claim held by another loop owner that keeps its lane leased, an oversized
// protected worktree with untracked files, and no live run. Until that ownership
// changes, no fallback interval may plan or collect again; releasing it must wake
// the loop at once, and the protected checkout must keep its untracked files and
// its claim until then.
func TestStrandedWorktreeWithEndedInfraStreakWaitsForOwnershipChange(t *testing.T) {
	f, l := passFixture(t, "item-held")
	l.cfg.ExitWhenDrained = false
	l.cfg.ItemWorktrees = true
	l.cfg.WorktreeDiskBudgetOverride = 1
	ctx := t.Context()
	now := l.cfg.Now().UTC()
	l.enablePollReader()
	defer func() {
		l.disableAndClosePollReader()
		l.closeIdleReader()
	}()

	const itemID, runID = "item-held", "run-held"
	_, worktree, _, _, _ := stageFixtureItemDir(t, f, itemID, runID)
	writeCollectFile(t, filepath.Join(worktree, "untracked-build.out"), strings.Repeat("x", 8192))

	foreign, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	foreign.PID = 2147483647
	strandSameOwnerClaim(t, f, l, Candidate{ItemID: itemID, LaneID: itemID, RunID: runID}, runID, foreign)

	l.mu.Lock()
	l.infraStreak = 1
	l.mu.Unlock()

	if l.activeCount() != 0 || l.hasStageFaults() {
		t.Fatalf("fixture has live work: active=%d stageFaults=%v", l.activeCount(), l.hasStageFaults())
	}
	snap := l.captureIdleState(ctx, nil, now)
	if snap == nil {
		t.Fatalf("captureIdleState = nil with an ended infrastructure streak of %d, no live run and nothing dispatchable: the loop would re-plan on every fallback tick", l.infrastructureStreak())
	}
	l.setIdleState(snap)

	// Settle: the first collection under the claim must keep the protected checkout.
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	requireWorktreeKept(t, worktree)

	// Unchanged fallback intervals: a pass or a background collection would run on each
	// tick the gates refuse. The count must stay at zero, with the bypassing gate named.
	const intervals = 6
	var wakes, scans int
	for i := 1; i <= intervals; i++ {
		at := now.Add(time.Duration(i) * 15 * time.Second)
		if !l.idleUnchanged(ctx, at) {
			wakes++
		}
		if !l.idleFallbackUnchanged(ctx, true) {
			scans++
		}
	}
	if wakes != 0 || scans != 0 {
		t.Fatalf("unchanged stranded ownership woke the loop %d time(s) and forced %d background scan(s) over %d fallback intervals; infrastructure streak=%d gates the idle wait", wakes, scans, intervals, l.infrastructureStreak())
	}
	requireWorktreeKept(t, worktree)

	// Releasing the ownership is a real change: it must wake the loop without another change.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.ReleaseLaneInTx(ctx, tx, itemID, "stranded ownership released", now.Add(time.Minute))
		return err
	})
	if l.idleUnchanged(ctx, now.Add(time.Minute)) {
		t.Fatal("releasing the stranded ownership did not wake the idle loop")
	}
}

func requireWorktreeKept(t *testing.T, worktree string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(worktree, "untracked-build.out")); err != nil {
		t.Fatalf("protected worktree lost its untracked file: %v", err)
	}
}
