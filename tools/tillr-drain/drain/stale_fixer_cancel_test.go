package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/trunkproof"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStaleFixerAutoCancelOnGreenAdvance(t *testing.T) {
	ctx := context.Background()
	f, l, queuedFixer, red := fixerRoutingFixture(t)

	// Also file a second fixer on the same red commit and park it blocked so we verify
	// only queued fixers are auto-cancelled.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "second red")
	red2 := runGit(t, f.root, "rev-parse", TrunkRef)
	blockedFixer, err := l.fileTrunkFixer(ctx, red2, []string{"go-tool/lint"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(red2): %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, blockedFixer, StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "owner",
			Reason: "conflict-owner",
		})
		return err
	})

	// While refs/tillr/green is at red (not strictly past red), neither fixer is cancelled.
	runGit(t, f.root, "update-ref", GreenRef, red)
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers at red: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateInQueue {
		t.Fatalf("queued fixer cancelled while green == red: state=%s", got)
	}

	// Advance trunk and refs/tillr/green strictly past red and red2.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "green tip")
	greenTip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, greenTip)

	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers after green advance: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateResolvedElsewhere {
		t.Fatalf("stale queued fixer state = %s, want %s", got, StateResolvedElsewhere)
	}
	// The quiet cancellation records the proof event that exempts it from the
	// resolved-elsewhere-after-run alert.
	if n := countStoreEvents(t, f.storePath, FixerProvedKind, queuedFixer); n != 1 {
		t.Fatalf("%s events for cancelled fixer = %d, want 1", FixerProvedKind, n)
	}
	if n := countStoreEvents(t, f.storePath, FixerProvedKind, blockedFixer); n != 0 {
		t.Fatalf("%s events for blocked fixer = %d, want 0", FixerProvedKind, n)
	}
	if got := fixerState(t, f, blockedFixer); got != StateBlocked {
		t.Fatalf("blocked fixer state = %s, want %s (only queued fixers auto-cancel)", got, StateBlocked)
	}
}

func TestStaleFixerAutoCancelOnCleanTrunkAdvance(t *testing.T) {
	ctx := context.Background()
	f, l, queuedFixer, _ := fixerRoutingFixture(t)

	// An unrecorded commit with no landing, no proof, and no green ref advance must NOT
	// cancel the queued fixer (the failure may still be live on trunk).
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "unverified advance")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers on unverified advance: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateInQueue {
		t.Fatalf("queued fixer cancelled on unverified trunk commit: state=%s", got)
	}

	// Once a clean landing is recorded on the newer trunk tip, the stale queued fixer is
	// automatically cancelled.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "item-clean", "run-clean", tip, 1)
	})
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers after clean landing: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateResolvedElsewhere {
		t.Fatalf("stale queued fixer state after clean trunk advance = %s, want %s", got, StateResolvedElsewhere)
	}
}

func TestStaleFixerAutoCancelSkipsFailedTipAndCurrentTip(t *testing.T) {
	ctx := context.Background()
	f, l, oldFixer, _ := fixerRoutingFixture(t)

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "newer tip")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	tipFixer, err := l.fileTrunkFixer(ctx, tip, []string{"go-tool/lint"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(tip): %v", err)
	}

	// Record a landing at tip, but mark tip as failed in trunk_proofs: neither fixer
	// should be cancelled because the trunk advance is not clean.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := recordFixtureLanding(tx, "item-next", "run-next", tip, 1); err != nil {
			return err
		}
		return trunkproof.RecordState(tx, tip, trunkproof.StateFailed, l.cfg.Now().UTC())
	})
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers on failed tip: %v", err)
	}
	if got := fixerState(t, f, oldFixer); got != StateInQueue {
		t.Fatalf("oldFixer cancelled despite failed trunk proof at tip: state=%s", got)
	}
	if got := fixerState(t, f, tipFixer); got != StateInQueue {
		t.Fatalf("tipFixer cancelled despite failed trunk proof at tip: state=%s", got)
	}

	// Once tip is proved clean in trunk_proofs, oldFixer (behind tip) is cancelled, while
	// tipFixer (targeting tip itself, not strictly behind it) remains queued.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := trunkproof.RecordState(tx, tip, trunkproof.StateProving, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return trunkproof.RecordState(tx, tip, trunkproof.StateProved, l.cfg.Now().UTC())
	})
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers on proved tip: %v", err)
	}
	if got := fixerState(t, f, oldFixer); got != StateResolvedElsewhere {
		t.Fatalf("oldFixer state after proved tip = %s, want %s", got, StateResolvedElsewhere)
	}
	if got := fixerState(t, f, tipFixer); got != StateInQueue {
		t.Fatalf("tipFixer targeting current tip was wrongly cancelled: state=%s", got)
	}
}
